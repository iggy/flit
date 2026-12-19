package llmtest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/iggy/flit/server/internal/llm/llmtest"
)

// decideBody is a request asking the named predicates.
func decideBody(model, input string, names ...string) string {
	var qs []llmtest.DecisionQuestion
	for _, n := range names {
		qs = append(qs, llmtest.DecisionQuestion{Type: "predicate", Name: n, Instructions: "about " + n})
	}
	b, _ := json.Marshal(map[string]any{"model": model, "input": input, "questions": qs})
	return string(b)
}

// decide POSTs body to the fake's /decisions and returns the status and body.
func decide(t *testing.T, s *llmtest.Server, auth, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.BaseURL()+"/decisions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// answers is the shape of a decisions reply.
type answers struct {
	Model   string `json:"model"`
	Answers []struct {
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Probability *float64 `json:"probability"`
	} `json:"answers"`
	Usage struct {
		InputTokens int `json:"input_tokens"`
	} `json:"usage"`
}

func parse(t *testing.T, body string) answers {
	t.Helper()
	var a answers
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatalf("reply %q: %v", body, err)
	}
	return a
}

func TestDecisionsQueue(t *testing.T) {
	s := llmtest.New(t)
	s.PushDecisions(
		llmtest.Decision{Probabilities: map[string]float64{"reversible": 0.1, "harmful": 0.9}, InputTokens: 7},
		llmtest.Decision{Probabilities: map[string]float64{"reversible": 0.8, "harmful": 0.2}, Model: "answerer"},
	)

	// The answers follow the request's question order, not the map's.
	status, body := decide(t, s, "Bearer k1", decideBody("gw/m", "rm -rf /", "harmful", "reversible"))
	if status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	a := parse(t, body)
	if a.Model != "gw/m" || a.Usage.InputTokens != 7 || len(a.Answers) != 2 {
		t.Fatalf("reply = %s", body)
	}
	if a.Answers[0].Name != "harmful" || a.Answers[0].Type != "predicate" || *a.Answers[0].Probability != 0.9 ||
		a.Answers[1].Name != "reversible" || *a.Answers[1].Probability != 0.1 {
		t.Errorf("answers = %s", body)
	}

	// The next request takes the next one.
	_, body = decide(t, s, "", decideBody("gw/m", "ls", "reversible", "harmful"))
	a = parse(t, body)
	if a.Model != "answerer" || *a.Answers[0].Probability != 0.8 || *a.Answers[1].Probability != 0.2 {
		t.Errorf("second reply = %s", body)
	}

	reqs := s.DecisionRequests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v", reqs)
	}
	if reqs[0].Model != "gw/m" || reqs[0].Input != "rm -rf /" || reqs[0].Auth != "Bearer k1" ||
		len(reqs[0].Questions) != 2 || reqs[0].Questions[0] != (llmtest.DecisionQuestion{Type: "predicate", Name: "harmful", Instructions: "about harmful"}) {
		t.Errorf("request 0 = %+v", reqs[0])
	}
	if reqs[1].Input != "ls" || reqs[1].Auth != "" {
		t.Errorf("request 1 = %+v", reqs[1])
	}

	// Nothing is left.
	status, body = decide(t, s, "", decideBody("gw/m", "pwd", "harmful"))
	if status != http.StatusInternalServerError || !strings.Contains(body, "llmtest: no scripted decision") {
		t.Errorf("empty queue: %d %s", status, body)
	}
	if len(s.DecisionRequests()) != 3 {
		t.Error("the unanswered request wasn't recorded")
	}
}

func TestDecisionsHaveTheirOwnQueue(t *testing.T) {
	s := llmtest.New(t)
	s.Push(llmtest.Response{Chunks: llmtest.Text("hi")})
	s.PushDecisions(llmtest.Decision{Probabilities: map[string]float64{"q": 0.5}})

	if status, body := decide(t, s, "", decideBody("m", "x", "q")); status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	// The chat script is still there, and the decision request isn't a chat
	// request.
	if len(s.Requests()) != 0 {
		t.Errorf("chat requests = %d", len(s.Requests()))
	}
	req, _ := http.NewRequest(http.MethodPost, s.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"m","messages":[]}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"hi"`) {
		t.Errorf("chat: %d %s", resp.StatusCode, b)
	}
	if len(s.DecisionRequests()) != 1 {
		t.Errorf("decision requests = %d", len(s.DecisionRequests()))
	}
}

func TestDecideFunc(t *testing.T) {
	s := llmtest.New(t)
	s.DecideFunc = func(r llmtest.DecisionRequest) llmtest.Decision {
		if strings.Contains(r.Input, "rm") {
			return llmtest.Decision{Probabilities: map[string]float64{"harmful": 0.99}}
		}
		return llmtest.Decision{Probabilities: map[string]float64{"harmful": 0.01}}
	}
	for input, want := range map[string]float64{"rm -rf build": 0.99, "ls": 0.01} {
		_, body := decide(t, s, "", decideBody("m", input, "harmful"))
		a := parse(t, body)
		if len(a.Answers) != 1 || *a.Answers[0].Probability != want {
			t.Errorf("%q: %s", input, body)
		}
	}

	// The queue goes first.
	s.PushDecisions(llmtest.Decision{Probabilities: map[string]float64{"harmful": 0.5}})
	_, body := decide(t, s, "", decideBody("m", "rm x", "harmful"))
	if a := parse(t, body); *a.Answers[0].Probability != 0.5 {
		t.Errorf("queued: %s", body)
	}
	_, body = decide(t, s, "", decideBody("m", "rm x", "harmful"))
	if a := parse(t, body); *a.Answers[0].Probability != 0.99 {
		t.Errorf("after the queue: %s", body)
	}
}

func TestDecisionsRefusalAndMissing(t *testing.T) {
	s := llmtest.New(t)
	s.PushDecisions(
		llmtest.Decision{Refuse: []string{"a"}, Probabilities: map[string]float64{"b": 0.4}},
		// "c" is in neither list, so it is left out; Refuse wins over
		// Probabilities.
		llmtest.Decision{Refuse: []string{"a"}, Probabilities: map[string]float64{"a": 0.1, "b": 0.2}},
	)
	_, body := decide(t, s, "", decideBody("m", "x", "a", "b"))
	a := parse(t, body)
	if len(a.Answers) != 2 || a.Answers[0].Type != "refusal" || a.Answers[0].Probability != nil ||
		a.Answers[1].Type != "predicate" || *a.Answers[1].Probability != 0.4 {
		t.Errorf("refusal: %s", body)
	}

	_, body = decide(t, s, "", decideBody("m", "x", "a", "b", "c"))
	a = parse(t, body)
	if len(a.Answers) != 2 || a.Answers[0].Name != "a" || a.Answers[0].Type != "refusal" || a.Answers[1].Name != "b" {
		t.Errorf("missing: %s", body)
	}
}

func TestDecisionsStatusAndBody(t *testing.T) {
	s := llmtest.New(t)
	s.PushDecisions(
		llmtest.Decision{Status: 429, Body: `{"error":{"message":"slow down"}}`},
		llmtest.Decision{Status: 404, Body: "no such model"},
		llmtest.Decision{Body: "<html>not json</html>"},
	)
	status, body := decide(t, s, "", decideBody("m", "x", "q"))
	if status != 429 || body != `{"error":{"message":"slow down"}}` {
		t.Errorf("429: %d %s", status, body)
	}
	status, body = decide(t, s, "", decideBody("m", "x", "q"))
	if status != 404 || body != "no such model" {
		t.Errorf("404: %d %s", status, body)
	}
	status, body = decide(t, s, "", decideBody("m", "x", "q"))
	if status != 200 || body != "<html>not json</html>" {
		t.Errorf("verbatim: %d %s", status, body)
	}
}

func TestDecisionsBadRequest(t *testing.T) {
	s := llmtest.New(t)
	s.PushDecisions(llmtest.Decision{Probabilities: map[string]float64{"q": 1}})
	if status, _ := decide(t, s, "", "not json"); status != http.StatusBadRequest {
		t.Errorf("status = %d", status)
	}
	// It didn't use up the queued answer.
	if status, _ := decide(t, s, "", decideBody("m", "x", "q")); status != 200 {
		t.Errorf("status = %d", status)
	}
}

func TestDecisionsDelay(t *testing.T) {
	s := llmtest.New(t)
	s.PushDecisions(
		llmtest.Decision{Delay: 150 * time.Millisecond, Probabilities: map[string]float64{"q": 0.5}},
		llmtest.Decision{Delay: time.Minute, Probabilities: map[string]float64{"q": 0.5}},
	)
	start := time.Now()
	if status, _ := decide(t, s, "", decideBody("m", "x", "q")); status != 200 {
		t.Errorf("status = %d", status)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("answered after %v", d)
	}

	// A client that gives up frees the server (Close would hang otherwise).
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL()+"/decisions", strings.NewReader(decideBody("m", "x", "q")))
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Error("the delayed request answered")
	}
}
