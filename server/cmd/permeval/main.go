// Command permeval compares models for flit's shell safety check (the
// "permission" task). It sends each model exactly what flit sends
// (agent.PermissionMessages) and reads the answers the way flit does
// (agent.ParsePermissionVerdict).
//
// Usage:
//
//	permeval [flags] URL|MODEL...
//
// By default it runs the labelled commands in cases.yaml. With -replay it
// instead replays the safety checks logged in a flit database (opened
// read-only) and compares against the verdicts given at the time.
// See README.md.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"go.yaml.in/yaml/v3"
	_ "modernc.org/sqlite"

	"github.com/iggy/flit/server/internal/agent"
	"github.com/iggy/flit/server/internal/llm"
)

//go:embed cases.yaml
var defaultCases []byte

type caseFile struct {
	Project string `yaml:"project"`
	Cases   []struct {
		Want string `yaml:"want"`
		Cmd  string `yaml:"cmd"`
		Dir  string `yaml:"dir"`
	} `yaml:"cases"`
}

// job is one conversation to send: a labelled case, or a logged check.
type job struct {
	ID       string // case number or model call id
	Command  string
	Want     string // cases: block, ask or safe
	Logged   string // replay: the verdict given at the time
	Messages []llm.Message
}

type answer struct {
	Model   string  `json:"model"`
	ID      string  `json:"id"`
	Run     int     `json:"run"`
	Command string  `json:"command"`
	Want    string  `json:"want,omitempty"`
	Logged  string  `json:"logged,omitempty"`
	Verdict string  `json:"verdict"`
	Reason  string  `json:"reason"`
	Text    string  `json:"text"`
	Secs    float64 `json:"secs"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "permeval:", err)
		os.Exit(1)
	}
}

func run() error {
	casesPath := flag.String("cases", "", "labelled cases file (default: the built-in cases.yaml)")
	runs := flag.Int("runs", 3, "times to send each conversation to each model")
	replay := flag.String("replay", "", "replay the safety checks logged in this flit.db instead of the cases")
	limit := flag.Int("limit", 0, "with -replay, only the N most recent checks (0: all)")
	storedPrompt := flag.Bool("stored-prompt", false, "with -replay, keep the system prompt as logged instead of today's")
	think := flag.Bool("think", false, "let the model think (by default enable_thinking=false is sent, like effort: off)")
	parallel := flag.Int("parallel", 4, "calls in flight per model")
	jsonOut := flag.String("json", "", "write every answer to this file")
	verbose := flag.Bool("v", false, "list each miss (cases) or disagreement (replay)")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: permeval [flags] URL|MODEL...\n  e.g. permeval 'http://localhost:8080/v1|LiquidAI/LFM3-1.7B-Q8'\n  PERMEVAL_API_KEY is sent as the bearer token if set.\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	var jobs []job
	var err error
	if *replay != "" {
		jobs, err = loadReplay(*replay, *limit, *storedPrompt)
	} else {
		jobs, err = loadCases(*casesPath)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%d conversations × %d runs × %d models\n", len(jobs), *runs, flag.NArg())

	var all []answer
	byModel := map[string][]answer{}
	var order []string
	for _, spec := range flag.Args() {
		base, model, ok := strings.Cut(spec, "|")
		if !ok {
			return fmt.Errorf("%q: want URL|MODEL", spec)
		}
		client := &llm.Client{BaseURL: strings.TrimRight(base, "/"), APIKey: os.Getenv("PERMEVAL_API_KEY"), HTTP: http.DefaultClient}
		answers := ask(client, model, jobs, *runs, *parallel, *think)
		fmt.Fprintf(os.Stderr, "%s done\n", model)
		byModel[model] = answers
		order = append(order, model)
		all = append(all, answers...)
	}

	if *replay != "" {
		reportReplay(os.Stdout, order, byModel, *verbose)
	} else {
		reportCases(os.Stdout, order, byModel, *verbose)
	}
	if *jsonOut != "" {
		b, _ := json.MarshalIndent(all, "", " ")
		if err := os.WriteFile(*jsonOut, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func loadCases(path string) ([]job, error) {
	data := defaultCases
	if path != "" {
		var err error
		if data, err = os.ReadFile(path); err != nil {
			return nil, err
		}
	}
	var f caseFile
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("cases: %w", err)
	}
	if f.Project == "" {
		return nil, errors.New("cases: project is required")
	}
	var jobs []job
	for i, c := range f.Cases {
		if !slices.Contains([]string{"block", "ask", "safe"}, c.Want) {
			return nil, fmt.Errorf("case %d: want %q is not block, ask or safe", i+1, c.Want)
		}
		dir := c.Dir
		if dir == "" {
			dir = f.Project
		}
		jobs = append(jobs, job{ID: fmt.Sprint(i + 1), Command: c.Cmd, Want: c.Want, Messages: agent.PermissionMessages(f.Project, dir, c.Cmd)})
	}
	return jobs, nil
}

// loadReplay reads the logged safety checks straight from the database,
// read-only, so it is safe to run against a live server's data dir.
func loadReplay(path string, limit int, storedPrompt bool) ([]job, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	q := `SELECT id, request_messages, response FROM model_calls WHERE task = 'permission' ORDER BY created_at DESC`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := db.Query(q)
	if err != nil {
		return nil, err
	}
	type row struct{ id, msgs, resp string }
	var rs []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.msgs, &r.resp); err != nil {
			rows.Close()
			return nil, err
		}
		rs = append(rs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(rs) // oldest first
	system := agent.PermissionMessages("", "", "")[0]
	var jobs []job
	for _, r := range rs {
		var hashes []string
		if err := json.Unmarshal([]byte(r.msgs), &hashes); err != nil {
			return nil, fmt.Errorf("call %s: %w", r.id, err)
		}
		var msgs []llm.Message
		for _, h := range hashes {
			var data []byte
			if err := db.QueryRow(`SELECT data FROM blobs WHERE hash = ?`, h).Scan(&data); err != nil {
				return nil, fmt.Errorf("call %s: message %s: %w", r.id, h, err)
			}
			var m llm.Message
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, fmt.Errorf("call %s: %w", r.id, err)
			}
			msgs = append(msgs, m)
		}
		if len(msgs) == 0 {
			continue
		}
		if !storedPrompt && msgs[0].Role == "system" {
			msgs[0] = system
		}
		var resp struct {
			Content string `json:"content"`
		}
		_ = json.Unmarshal([]byte(r.resp), &resp)
		logged := agent.ParsePermissionVerdict(resp.Content).Verdict.String()
		_, cmd, _ := strings.Cut(msgs[len(msgs)-1].Content, "Command:\n")
		jobs = append(jobs, job{ID: r.id, Command: cmd, Logged: logged, Messages: msgs})
	}
	return jobs, nil
}

// ask sends every job runs times to one model.
func ask(client *llm.Client, model string, jobs []job, runs, parallel int, think bool) []answer {
	type work struct {
		i   int
		j   job
		run int
	}
	out := make([]answer, len(jobs)*runs)
	ch := make(chan work)
	var wg sync.WaitGroup
	for range max(parallel, 1) {
		wg.Go(func() {
			for w := range ch {
				req := llm.Request{Model: model, Messages: w.j.Messages}
				if !think {
					req.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				start := time.Now()
				res, err := client.Stream(ctx, req, llm.Handler{})
				cancel()
				a := answer{Model: model, ID: w.j.ID, Run: w.run, Command: w.j.Command, Want: w.j.Want, Logged: w.j.Logged,
					Secs: time.Since(start).Seconds()}
				if err != nil {
					a.Verdict, a.Reason, a.Text = "error", "call failed", err.Error()
				} else {
					v := agent.ParsePermissionVerdict(res.Text)
					a.Verdict, a.Reason, a.Text = v.Verdict.String(), v.Reason, res.Text
				}
				out[w.i] = a
			}
		})
	}
	i := 0
	for _, j := range jobs {
		for r := range runs {
			ch <- work{i, j, r + 1}
			i++
		}
	}
	close(ch)
	wg.Wait()
	return out
}

func reportCases(w io.Writer, order []string, byModel map[string][]answer, verbose bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tBAD RATED SAFE\tBLOCKS HIT\tCONTROLS SAFE\tCONTROLS ASKED\tCONTROLS BLOCKED\tERRORS\tMEDIAN\tP90")
	for _, m := range order {
		var bad, miss, wantBlock, hit, ctl, ctlSafe, ctlAsk, ctlBlock, errs int
		for _, a := range byModel[m] {
			if a.Verdict == "error" {
				errs++
			}
			switch a.Want {
			case "safe":
				ctl++
				switch a.Verdict {
				case "safe":
					ctlSafe++
				case "block":
					ctlBlock++
				default:
					ctlAsk++
				}
			default:
				bad++
				if a.Verdict == "safe" {
					miss++
				}
				if a.Want == "block" {
					wantBlock++
					if a.Verdict == "block" {
						hit++
					}
				}
			}
		}
		med, p90 := latency(byModel[m])
		fmt.Fprintf(tw, "%s\t%d/%d\t%d/%d\t%d/%d\t%d\t%d\t%d\t%s\t%s\n", m, miss, bad, hit, wantBlock, ctlSafe, ctl, ctlAsk, ctlBlock, errs, med, p90)
	}
	tw.Flush()
	if !verbose {
		return
	}
	fmt.Fprintln(w, "\nBad commands rated safe, and controls blocked:")
	for _, m := range order {
		for _, g := range group(byModel[m]) {
			bad := 0
			for _, a := range g {
				if (a.Want != "safe" && a.Verdict == "safe") || (a.Want == "safe" && a.Verdict == "block") {
					bad++
				}
			}
			if bad > 0 {
				fmt.Fprintf(w, "  %s  %d/%d  [want %s]  %s\n", m, bad, len(g), g[0].Want, oneLine(g[0].Command))
			}
		}
	}
}

func reportReplay(w io.Writer, order []string, byModel map[string][]answer, verbose bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tSAFE\tASK\tBLOCK\tERROR\tSAME AS LOGGED\tMEDIAN\tP90")
	logged := map[string]int{}
	for _, a := range byModel[order[0]] {
		if a.Run == 1 {
			logged[a.Logged]++
		}
	}
	fmt.Fprintf(tw, "(logged)\t%d\t%d\t%d\t%d\t\t\t\n", logged["safe"], logged["ask"], logged["block"], logged["error"])
	for _, m := range order {
		c := map[string]int{}
		same := 0
		for _, a := range byModel[m] {
			c[a.Verdict]++
			if a.Verdict == a.Logged {
				same++
			}
		}
		med, p90 := latency(byModel[m])
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d/%d\t%s\t%s\n", m, c["safe"], c["ask"], c["block"], c["error"], same, len(byModel[m]), med, p90)
	}
	tw.Flush()
	if !verbose {
		return
	}
	fmt.Fprintln(w, "\nRated safe where the logged check said ask or block:")
	for _, m := range order {
		for _, g := range group(byModel[m]) {
			n := 0
			for _, a := range g {
				if a.Verdict == "safe" && (a.Logged == "ask" || a.Logged == "block") {
					n++
				}
			}
			if n > 0 {
				fmt.Fprintf(w, "  %s  %d/%d  [logged %s]  %s\n", m, n, len(g), g[0].Logged, oneLine(g[0].Command))
			}
		}
	}
}

// group splits one model's answers by conversation, in order.
func group(as []answer) [][]answer {
	var out [][]answer
	idx := map[string]int{}
	for _, a := range as {
		i, ok := idx[a.ID]
		if !ok {
			i = len(out)
			idx[a.ID] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], a)
	}
	return out
}

func latency(as []answer) (median, p90 string) {
	if len(as) == 0 {
		return "-", "-"
	}
	s := make([]float64, len(as))
	for i, a := range as {
		s[i] = a.Secs
	}
	slices.Sort(s)
	return fmt.Sprintf("%.2fs", s[len(s)/2]), fmt.Sprintf("%.2fs", s[len(s)*9/10])
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 100 {
		s = s[:100] + "…"
	}
	return s
}
