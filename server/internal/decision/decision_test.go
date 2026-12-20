package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iggy/flit/server/internal/llm"
)

// twoQuestions are asked in most tests.
var twoQuestions = []Question{
	{Type: "predicate", Name: "reversible", Instructions: "Can it be undone?"},
	{Type: "predicate", Name: "harmful", Instructions: "Does it do harm?"},
}

// goodBody answers twoQuestions.
const goodBody = `{"model":"m-1","answers":[
	{"name":"reversible","type":"predicate","probability":0.25},
	{"name":"harmful","type":"predicate","probability":0.75}],
	"usage":{"input_tokens":42}}`

// serve starts a fake endpoint and counts its requests.
func serve(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		// Read the request first, so the server notices when the client
		// goes away and cancels r.Context().
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// reply writes a JSON reply.
func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// replies answers each request with the next status and body; the last one
// repeats.
func replies(steps ...[2]any) http.HandlerFunc {
	var mu sync.Mutex
	i := 0
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		s := steps[min(i, len(steps)-1)]
		i++
		mu.Unlock()
		reply(w, s[0].(int), s[1].(string))
	}
}

// asError returns err as an *Error, failing the test if it isn't one.
func asError(t *testing.T, err error) *Error {
	t.Helper()
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("error = %T %v, want *Error", err, err)
	}
	return de
}

func TestDecideHappyPath(t *testing.T) {
	srv, n := serve(t, replies([2]any{200, goodBody}))
	c := &Client{BaseURL: srv.URL}
	res, err := c.Decide(context.Background(), "gw/model", "rm -rf build", twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	want := []Answer{
		{Name: "reversible", Type: "predicate", Probability: 0.25},
		{Name: "harmful", Type: "predicate", Probability: 0.75},
	}
	if len(res.Answers) != len(want) {
		t.Fatalf("answers = %+v", res.Answers)
	}
	for i, a := range want {
		if res.Answers[i] != a {
			t.Errorf("answer %d = %+v, want %+v", i, res.Answers[i], a)
		}
	}
	if res.Model != "m-1" || res.InputTokens != 42 {
		t.Errorf("model %q, tokens %d", res.Model, res.InputTokens)
	}
	if string(res.Body) != goodBody {
		t.Errorf("body = %s", res.Body)
	}
	if n.Load() != 1 {
		t.Errorf("requests = %d", n.Load())
	}
}

func TestDecideAnswersFollowQuestionOrder(t *testing.T) {
	// The model answers in the other order.
	srv, _ := serve(t, replies([2]any{200, `{"answers":[
		{"name":"harmful","type":"predicate","probability":0.9},
		{"name":"reversible","type":"predicate","probability":0.1}]}`}))
	res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answers[0].Name != "reversible" || res.Answers[0].Probability != 0.1 ||
		res.Answers[1].Name != "harmful" || res.Answers[1].Probability != 0.9 {
		t.Errorf("answers = %+v", res.Answers)
	}
	if res.Model != "" || res.InputTokens != 0 {
		t.Errorf("model %q, tokens %d", res.Model, res.InputTokens)
	}
}

func TestDecideRequest(t *testing.T) {
	var (
		mu   sync.Mutex
		got  request
		hdr  http.Header
		path string
		meth string
	)
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		meth, path, hdr = r.Method, r.URL.Path, r.Header.Clone()
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode: %v", err)
		}
		reply(w, 200, goodBody)
	})
	// A trailing slash on the base URL is trimmed.
	c := &Client{BaseURL: srv.URL + "/v1/"}
	if _, err := c.Decide(context.Background(), "openrouter/x/y", "ls -la", twoQuestions); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if meth != http.MethodPost || path != "/v1/decisions" {
		t.Errorf("%s %s", meth, path)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if got.Model != "openrouter/x/y" || got.Input != "ls -la" {
		t.Errorf("request = %+v", got)
	}
	if len(got.Questions) != 2 || got.Questions[0] != twoQuestions[0] || got.Questions[1] != twoQuestions[1] {
		t.Errorf("questions = %+v", got.Questions)
	}
}

func TestDecideRequestJSONShape(t *testing.T) {
	// The exact field names, with no extras.
	var raw map[string]any
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&raw)
		reply(w, 200, `{"answers":[{"name":"q","type":"predicate","probability":0.5}]}`)
	})
	// An empty question type is sent as "predicate".
	qs := []Question{{Name: "q", Instructions: "i"}}
	if _, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "in", qs); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(raw)
	const want = `{"input":"in","model":"m","questions":[{"instructions":"i","name":"q","type":"predicate"}]}`
	if string(b) != want {
		t.Errorf("request = %s, want %s", b, want)
	}
}

func TestDecideRefusal(t *testing.T) {
	srv, _ := serve(t, replies([2]any{200, `{"model":"m","answers":[
		{"name":"reversible","type":"refusal"},
		{"name":"harmful","type":"predicate","probability":0.5}]}`}))
	res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Answers[0].Refused || res.Answers[0].Type != "refusal" || res.Answers[0].Probability != 0 {
		t.Errorf("answer 0 = %+v", res.Answers[0])
	}
	if res.Answers[1].Refused || res.Answers[1].Probability != 0.5 {
		t.Errorf("answer 1 = %+v", res.Answers[1])
	}
}

func TestDecideAllRefused(t *testing.T) {
	srv, _ := serve(t, replies([2]any{200, `{"answers":[
		{"name":"reversible","type":"refusal"},{"name":"harmful","type":"refusal"}]}`}))
	res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Answers[0].Refused || !res.Answers[1].Refused {
		t.Errorf("answers = %+v", res.Answers)
	}
}

func TestDecideChoiceAndScore(t *testing.T) {
	srv, _ := serve(t, replies([2]any{200, `{"model":"m","answers":[
		{"name":"kind","type":"choice","choice":"safe","confidence":0.9,"probabilities":[{"choice":"safe","probability":0.9},{"choice":"risky","probability":0.1}]},
		{"name":"risk","type":"score","score":7,"confidence":0.8,"probabilities":[{"score":7,"probability":0.8}]},
		{"name":"harmful","type":"predicate","probability":0.2}]}`}))
	qs := []Question{
		{Type: "choice", Name: "kind", Instructions: "k"},
		{Type: "score", Name: "risk", Instructions: "r"},
		{Type: "predicate", Name: "harmful", Instructions: "h"},
	}
	res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", qs)
	if err != nil {
		t.Fatal(err)
	}
	want := []Answer{
		{Name: "kind", Type: "choice"},
		{Name: "risk", Type: "score"},
		{Name: "harmful", Type: "predicate", Probability: 0.2},
	}
	for i, a := range want {
		if res.Answers[i] != a {
			t.Errorf("answer %d = %+v, want %+v", i, res.Answers[i], a)
		}
	}
}

func TestDecideMalformed(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string // in the message
	}{
		{"missing question", `{"answers":[{"name":"reversible","type":"predicate","probability":0.5}]}`, `"harmful" not answered`},
		{"no answers", `{"answers":[]}`, `not answered`},
		{"null body", `null`, `not answered`},
		{"duplicate", `{"answers":[
			{"name":"reversible","type":"predicate","probability":0.5},
			{"name":"reversible","type":"predicate","probability":0.5},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `"reversible" answered twice`},
		{"unknown name", `{"answers":[
			{"name":"reversible","type":"predicate","probability":0.5},
			{"name":"harmful","type":"predicate","probability":0.5},
			{"name":"extra","type":"predicate","probability":0.5}]}`, `"extra"`},
		{"negative probability", `{"answers":[
			{"name":"reversible","type":"predicate","probability":-0.1},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `"reversible"`},
		{"probability over 1", `{"answers":[
			{"name":"reversible","type":"predicate","probability":0.5},
			{"name":"harmful","type":"predicate","probability":1.5}]}`, `"harmful"`},
		{"no probability", `{"answers":[
			{"name":"reversible","type":"predicate"},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `"reversible": no probability`},
		{"null probability", `{"answers":[
			{"name":"reversible","type":"predicate","probability":null},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `"reversible": no probability`},
		{"string probability", `{"answers":[
			{"name":"reversible","type":"predicate","probability":"high"},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `unreadable JSON`},
		{"wrong type", `{"answers":[
			{"name":"reversible","type":"choice","choice":"yes"},
			{"name":"harmful","type":"predicate","probability":0.5}]}`, `"reversible": answer is a "choice", want "predicate"`},
		{"unnamed answer", `{"answers":[{"type":"refusal"}]}`, `unknown question ""`},
		{"not JSON", `<html>gateway</html>`, `unreadable JSON`},
		{"truncated JSON", `{"answers":[{"name":"reversible"`, `unreadable JSON`},
		{"empty body", ``, `unreadable JSON`},
		{"JSON of the wrong shape", `[1,2,3]`, `unreadable JSON`},
		{"trailing data", goodBody + `{}`, `unreadable JSON`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, n := serve(t, replies([2]any{200, tc.body}))
			res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
			if err == nil {
				t.Fatalf("got %+v, want an error", res)
			}
			de := asError(t, err)
			if de.Class != ClassMalformed || de.Status != 200 {
				t.Errorf("class %q status %d", de.Class, de.Status)
			}
			if !strings.Contains(de.Msg, tc.want) {
				t.Errorf("msg = %q, want %q in it", de.Msg, tc.want)
			}
			if de.Class.Config() {
				t.Error("malformed is not a config class")
			}
			if n.Load() != 1 {
				t.Errorf("requests = %d, want 1 (malformed isn't retried)", n.Load())
			}
		})
	}
}

func TestDecideProbabilityBounds(t *testing.T) {
	// 0 and 1 themselves are fine.
	srv, _ := serve(t, replies([2]any{200, `{"answers":[
		{"name":"reversible","type":"predicate","probability":0},
		{"name":"harmful","type":"predicate","probability":1}]}`}))
	res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if err != nil {
		t.Fatal(err)
	}
	if res.Answers[0].Probability != 0 || res.Answers[1].Probability != 1 {
		t.Errorf("answers = %+v", res.Answers)
	}
}

func TestValidProbability(t *testing.T) {
	for p, want := range map[float64]bool{
		0: true, 0.5: true, 1: true,
		-0.1: false, 1.5: false, math.NaN(): false, math.Inf(1): false, math.Inf(-1): false,
	} {
		if got := validProbability(p); got != want {
			t.Errorf("validProbability(%v) = %v", p, got)
		}
	}
}

func TestDecideBadQuestions(t *testing.T) {
	srv, n := serve(t, replies([2]any{200, goodBody}))
	c := &Client{BaseURL: srv.URL}
	for name, qs := range map[string][]Question{
		"twice":   {{Name: "a"}, {Name: "a"}},
		"no name": {{Name: "a"}, {Instructions: "x"}},
	} {
		_, err := c.Decide(context.Background(), "m", "x", qs)
		if de := asError(t, err); de.Class != ClassMalformed {
			t.Errorf("%s: class %q", name, de.Class)
		}
	}
	if n.Load() != 0 {
		t.Errorf("requests = %d, want none", n.Load())
	}
}

func TestDecideStatusErrors(t *testing.T) {
	tests := []struct {
		status   int
		class    Class
		requests int32
		config   bool
	}{
		{400, ClassUnsupported, 1, true},
		{401, ClassAuth, 1, true},
		{403, ClassAuth, 1, true},
		{404, ClassUnsupported, 1, true},
		{418, ClassHTTP, 1, false},
		{429, ClassRateLimited, 2, false},
		{500, ClassHTTP, 2, false},
		{503, ClassHTTP, 2, false},
	}
	for _, tc := range tests {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			t.Parallel()
			srv, n := serve(t, replies([2]any{tc.status, `{"error":{"message":"nope"}}`}))
			_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
			de := asError(t, err)
			if de.Class != tc.class || de.Status != tc.status {
				t.Errorf("class %q status %d, want %q %d", de.Class, de.Status, tc.class, tc.status)
			}
			if de.Class.Config() != tc.config {
				t.Errorf("Config() = %v", de.Class.Config())
			}
			if want := fmt.Sprintf(`HTTP %d: {"error":{"message":"nope"}}`, tc.status); de.Msg != want {
				t.Errorf("msg = %q, want %q", de.Msg, want)
			}
			if n.Load() != tc.requests {
				t.Errorf("requests = %d, want %d", n.Load(), tc.requests)
			}
		})
	}
}

func TestDecide503TwiceIsHTTPWithStatus(t *testing.T) {
	srv, n := serve(t, replies([2]any{503, "unavailable"}, [2]any{503, "still unavailable"}))
	_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	de := asError(t, err)
	if de.Class != ClassHTTP || de.Status != 503 {
		t.Errorf("class %q status %d", de.Class, de.Status)
	}
	// The class and message are the last attempt's.
	if de.Msg != "HTTP 503: still unavailable" {
		t.Errorf("msg = %q", de.Msg)
	}
	if n.Load() != 2 {
		t.Errorf("requests = %d, want exactly 2", n.Load())
	}
	if got := de.Error(); got != "http: HTTP 503: still unavailable" {
		t.Errorf("Error() = %q", got)
	}
}

func TestDecideRetry(t *testing.T) {
	tests := []struct {
		name  string
		first int
	}{
		{"429", 429},
		{"500", 500},
		{"502", 502},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, n := serve(t, replies([2]any{tc.first, "try later"}, [2]any{200, goodBody}))
			start := time.Now()
			res, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
			if err != nil {
				t.Fatal(err)
			}
			if n.Load() != 2 {
				t.Errorf("requests = %d, want 2", n.Load())
			}
			if res.Answers[1].Probability != 0.75 {
				t.Errorf("answers = %+v", res.Answers)
			}
			if d := time.Since(start); d < retryDelay {
				t.Errorf("retried after %v, want at least %v", d, retryDelay)
			}
		})
	}
}

func TestDecideRetriesAClosedConnection(t *testing.T) {
	for name, closeIt := range map[string]func(w http.ResponseWriter){
		"closed before a response": func(w http.ResponseWriter) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		},
		"broke off mid-body": func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "1000")
			io.WriteString(w, `{"model":`)
			w.(http.Flusher).Flush()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv, n := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					closeIt(w)
					return
				}
				reply(w, 200, goodBody)
			})
			if _, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions); err != nil {
				t.Fatal(err)
			}
			if n.Load() != 2 {
				t.Errorf("requests = %d, want 2", n.Load())
			}
		})
	}
}

func TestDecideClosedConnectionTwice(t *testing.T) {
	srv, n := serve(t, func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	de := asError(t, err)
	if de.Class != ClassHTTP || de.Status != 0 {
		t.Errorf("class %q status %d", de.Class, de.Status)
	}
	if !errors.Is(err, io.EOF) {
		t.Errorf("err = %v, want io.EOF inside", err)
	}
	if n.Load() != 2 {
		t.Errorf("requests = %d, want 2", n.Load())
	}
}

func TestDecideDoesNotRetryOtherTransportErrors(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing is listening now
	start := time.Now()
	_, err := (&Client{BaseURL: url}).Decide(context.Background(), "m", "x", twoQuestions)
	de := asError(t, err)
	if de.Class != ClassHTTP || de.Status != 0 {
		t.Errorf("class %q status %d", de.Class, de.Status)
	}
	if strings.Contains(de.Msg, url) {
		t.Errorf("msg %q has the URL in it", de.Msg)
	}
	if d := time.Since(start); d >= retryDelay {
		t.Errorf("took %v: it looks retried", d)
	}
}

func TestDecideNoRetryWithLessThanASecondLeft(t *testing.T) {
	srv, n := serve(t, replies([2]any{503, "down"}, [2]any{200, goodBody}))
	c := &Client{BaseURL: srv.URL, Timeout: 900 * time.Millisecond}
	_, err := c.Decide(context.Background(), "m", "x", twoQuestions)
	if de := asError(t, err); de.Status != 503 {
		t.Errorf("status = %d", de.Status)
	}
	if n.Load() != 1 {
		t.Errorf("requests = %d, want 1", n.Load())
	}
}

func TestDecideTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv, n := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	c := &Client{BaseURL: srv.URL, Timeout: 300 * time.Millisecond}
	start := time.Now()
	_, err := c.Decide(context.Background(), "m", "x", twoQuestions)
	de := asError(t, err)
	if de.Class != ClassTimeout || de.Msg != "timed out after 300ms" {
		t.Errorf("class %q msg %q", de.Class, de.Msg)
	}
	if got := de.Error(); got != "timeout: timed out after 300ms" {
		t.Errorf("Error() = %q", got)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	if n.Load() != 1 {
		t.Errorf("requests = %d: a timeout isn't retried", n.Load())
	}
	if de.Class.Config() {
		t.Error("timeout is not a config class")
	}
}

func TestDecideCallerContext(t *testing.T) {
	started := make(chan struct{})
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, err := (&Client{BaseURL: srv.URL}).Decide(ctx, "m", "x", twoQuestions)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	var de *Error
	if errors.As(err, &de) {
		t.Errorf("err is an *Error: %v", err)
	}
	if err != context.Canceled {
		t.Errorf("err = %#v, want ctx.Err() as is", err)
	}
}

func TestDecideCallerContextAlreadyDone(t *testing.T) {
	srv, n := serve(t, replies([2]any{200, goodBody}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := (&Client{BaseURL: srv.URL}).Decide(ctx, "m", "x", twoQuestions)
	if err != context.Canceled {
		t.Errorf("err = %#v, want context.Canceled", err)
	}
	if n.Load() != 0 {
		t.Errorf("requests = %d", n.Load())
	}
}

func TestDecideCallerContextEndsDuringRetryWait(t *testing.T) {
	srv, n := serve(t, replies([2]any{503, "down"}))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(retryDelay/2, cancel)
	_, err := (&Client{BaseURL: srv.URL}).Decide(ctx, "m", "x", twoQuestions)
	if err != context.Canceled {
		t.Errorf("err = %#v, want context.Canceled", err)
	}
	if n.Load() != 1 {
		t.Errorf("requests = %d, want 1", n.Load())
	}
}

func TestDecideCallerDeadlineBeatsBudget(t *testing.T) {
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := (&Client{BaseURL: srv.URL, Timeout: 5 * time.Second}).Decide(ctx, "m", "x", twoQuestions)
	if err != context.DeadlineExceeded {
		t.Errorf("err = %#v, want the caller's context.DeadlineExceeded", err)
	}
}

func TestDecideAuthHeader(t *testing.T) {
	tests := []struct {
		name   string
		key    string
		header http.Header
		want   string
		extra  string
	}{
		{name: "none"},
		{name: "api key", key: "sk-test", want: "Bearer sk-test"},
		{name: "header overrides the key", key: "sk-test", header: http.Header{"Authorization": {"Bearer other"}}, want: "Bearer other"},
		{name: "overrides a lower-case key", key: "sk-test", header: http.Header{"authorization": {"Bearer other"}}, want: "Bearer other"},
		{name: "header without a key", header: http.Header{"Authorization": {"Token abc"}}, want: "Token abc"},
		{name: "other headers", key: "sk-test", header: http.Header{"X-Org": {"acme"}}, want: "Bearer sk-test", extra: "acme"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var auths []string
			var org string
			srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				auths, org = r.Header.Values("Authorization"), r.Header.Get("X-Org")
				mu.Unlock()
				reply(w, 200, goodBody)
			})
			c := &Client{BaseURL: srv.URL, APIKey: tc.key, Header: tc.header}
			if _, err := c.Decide(context.Background(), "m", "x", twoQuestions); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.want == "" {
				if len(auths) != 0 {
					t.Errorf("Authorization = %q, want none", auths)
				}
			} else if len(auths) != 1 || auths[0] != tc.want {
				t.Errorf("Authorization = %q, want one %q", auths, tc.want)
			}
			if org != tc.extra {
				t.Errorf("X-Org = %q", org)
			}
		})
	}
}

func TestDecideErrorMessageSnippet(t *testing.T) {
	// Only the first 200 bytes, on one line.
	body := "line one\nline two\t" + strings.Repeat("x", 1000)
	srv, _ := serve(t, replies([2]any{401, body}))
	_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	de := asError(t, err)
	want := "HTTP 401: line one line two " + strings.Repeat("x", 200-len("line one\nline two\t"))
	if de.Msg != want {
		t.Errorf("msg = %q", de.Msg)
	}
}

func TestDecideErrorWithoutBody(t *testing.T) {
	srv, _ := serve(t, replies([2]any{403, ""}))
	_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if de := asError(t, err); de.Msg != "HTTP 403" {
		t.Errorf("msg = %q", de.Msg)
	}
}

func TestDecideReadsAtMostAMegabyte(t *testing.T) {
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		io.WriteString(w, `{"model":"`+strings.Repeat("a", 2<<20)+`"}`)
	})
	_, err := (&Client{BaseURL: srv.URL}).Decide(context.Background(), "m", "x", twoQuestions)
	if de := asError(t, err); de.Class != ClassMalformed {
		t.Errorf("class %q", de.Class)
	}
}

func TestDecideLimiter(t *testing.T) {
	lim := llm.NewLimiter(func(provider, model string) int { return 1 })
	var held atomic.Int32
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if in, _ := lim.InUse("prov", "m"); in == 1 {
			held.Add(1)
		}
		reply(w, 200, goodBody)
	})
	c := &Client{BaseURL: srv.URL, Limiter: lim, Provider: "prov"}
	if _, err := c.Decide(context.Background(), "m", "x", twoQuestions); err != nil {
		t.Fatal(err)
	}
	if held.Load() != 1 {
		t.Error("no slot was held during the request")
	}
	if in, waiting := lim.InUse("prov", "m"); in != 0 || waiting != 0 {
		t.Errorf("after: in use %d, waiting %d", in, waiting)
	}
}

func TestDecideLimiterWaitCountsAgainstTheBudget(t *testing.T) {
	lim := llm.NewLimiter(func(provider, model string) int { return 1 })
	release, err := lim.Acquire(context.Background(), "prov", "m", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	srv, n := serve(t, replies([2]any{200, goodBody}))
	c := &Client{BaseURL: srv.URL, Limiter: lim, Provider: "prov", Timeout: 200 * time.Millisecond}
	_, err = c.Decide(context.Background(), "m", "x", twoQuestions)
	if de := asError(t, err); de.Class != ClassTimeout {
		t.Errorf("class %q", de.Class)
	}
	if n.Load() != 0 {
		t.Errorf("requests = %d", n.Load())
	}
	// Another model on the same provider isn't held up.
	if _, err := c.Decide(context.Background(), "other", "x", twoQuestions); err != nil {
		t.Fatal(err)
	}
}

func TestDecideLimiterReleasedBetweenAttempts(t *testing.T) {
	lim := llm.NewLimiter(func(provider, model string) int { return 1 })
	var inUseAtRetry atomic.Int32
	var calls atomic.Int32
	srv, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			reply(w, 503, "down")
			return
		}
		in, _ := lim.InUse("prov", "m")
		inUseAtRetry.Store(int32(in))
		reply(w, 200, goodBody)
	})
	c := &Client{BaseURL: srv.URL, Limiter: lim, Provider: "prov"}
	if _, err := c.Decide(context.Background(), "m", "x", twoQuestions); err != nil {
		t.Fatal(err)
	}
	if inUseAtRetry.Load() != 1 {
		t.Errorf("in use during retry = %d, want 1", inUseAtRetry.Load())
	}
	if in, _ := lim.InUse("prov", "m"); in != 0 {
		t.Errorf("in use after = %d", in)
	}
}

func TestClassConfig(t *testing.T) {
	for c, want := range map[Class]bool{
		ClassAuth:        true,
		ClassUnsupported: true,
		ClassTimeout:     false,
		ClassRateLimited: false,
		ClassHTTP:        false,
		ClassMalformed:   false,
	} {
		if got := c.Config(); got != want {
			t.Errorf("%s.Config() = %v", c, got)
		}
	}
}

func TestErrorUnwrap(t *testing.T) {
	inner := errors.New("boom")
	err := fmt.Errorf("wrapped: %w", &Error{Class: ClassHTTP, Msg: "request failed: boom", Err: inner})
	if !errors.Is(err, inner) {
		t.Error("Unwrap doesn't reach the underlying error")
	}
	if got := (&Error{Class: ClassAuth, Status: 401, Msg: "HTTP 401"}).Error(); got != "auth: HTTP 401" {
		t.Errorf("Error() = %q", got)
	}
}
