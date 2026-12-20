// Package decision is a client for OpenAI-style Decisions endpoints
// (POST /decisions): typed questions in, probabilities out.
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
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/iggy/flit/server/internal/llm"
)

// DefaultTimeout is Decide's time budget when Client.Timeout is 0.
const DefaultTimeout = 8 * time.Second

const (
	// maxBody is the most of a response body that is read.
	maxBody = 1 << 20
	// maxSnippet is how much of an error response's body goes into an
	// Error's message.
	maxSnippet = 200
	// retryDelay is how long to wait before the one retry.
	retryDelay = 200 * time.Millisecond
	// retryMinBudget is the least time that must be left to retry.
	retryMinBudget = time.Second
)

// Answer and question types.
const (
	typePredicate = "predicate"
	typeRefusal   = "refusal"
)

// Question is one thing to ask the model about the input.
type Question struct {
	Type         string `json:"type"` // "predicate"
	Name         string `json:"name"`
	Instructions string `json:"instructions"`
}

// Answer is the model's answer to one Question.
type Answer struct {
	// Name is the question's name; Type is the answer's type, which is
	// "refusal" if the model declined.
	Name, Type string
	// Probability is a predicate's answer, 0 to 1. It is 0 for other types.
	Probability float64
	// Refused is set if the model declined to answer this question.
	Refused bool
}

// Result is a successful Decide.
type Result struct {
	// Answers has one Answer per question, in the order they were asked.
	Answers []Answer
	// Model is the response's "model": the model that answered.
	Model       string
	InputTokens int
	// Cost is the call's cost as the endpoint reported it (usage.cost,
	// usually USD); 0 when it didn't.
	Cost float64
	// Body is the response body as received, for recording.
	Body json.RawMessage
}

// Class says why a call failed.
type Class string

// The classes of failure.
const (
	ClassTimeout     Class = "timeout"      // the time budget ran out
	ClassRateLimited Class = "rate_limited" // 429
	ClassHTTP        Class = "http"         // any other failing status (5xx etc.) or transport error
	ClassMalformed   Class = "malformed"    // unreadable JSON, a question missing or answered twice, wrong answer type, probability outside 0..1 or NaN
	ClassAuth        Class = "auth"         // 401, 403
	ClassUnsupported Class = "unsupported"  // 404, or 400 (a model or provider that can't answer decisions)
)

// Config reports whether the class is a configuration problem (auth,
// unsupported) that won't fix itself, as opposed to a transient one.
func (c Class) Config() bool {
	return c == ClassAuth || c == ClassUnsupported
}

// Error is every error Decide returns, except the caller's own context
// ending (then ctx.Err() is returned as is).
type Error struct {
	Class Class
	// Status is the HTTP status, or 0 if there was none.
	Status int
	// Msg is a short human-readable detail, e.g. "timed out after 8s".
	Msg string
	// Err is the underlying error, if any.
	Err error
}

func (e *Error) Error() string { return string(e.Class) + ": " + e.Msg }

// Unwrap returns the underlying error, if any.
func (e *Error) Unwrap() error { return e.Err }

// Client calls a Decisions endpoint. It is safe for concurrent use.
type Client struct {
	// BaseURL is the provider's root, e.g. https://gw/v1; the endpoint is
	// BaseURL + "/decisions".
	BaseURL string
	// APIKey, if set, is sent as Authorization: Bearer.
	APIKey string
	// Header is sent with every request, overriding the client's own
	// headers, Authorization included.
	Header http.Header
	// HTTP is the client to use; nil means http.DefaultClient.
	HTTP *http.Client
	// Limiter, if set, caps concurrent calls per Provider and model. A slot
	// is held during each attempt, and waiting for one counts against
	// Timeout.
	Limiter  *llm.Limiter
	Provider string
	// Timeout is the whole budget for Decide, the retry included; 0 means
	// DefaultTimeout.
	Timeout time.Duration
}

// request is the wire form of a call.
type request struct {
	Model     string     `json:"model"`
	Input     string     `json:"input"`
	Questions []Question `json:"questions"`
}

// response is the wire form of a reply.
type response struct {
	Model   string `json:"model"`
	Answers []struct {
		Name        string   `json:"name"`
		Type        string   `json:"type"`
		Probability *float64 `json:"probability"`
	} `json:"answers"`
	Usage struct {
		InputTokens float64 `json:"input_tokens"`
		// Cost is what gateways such as gomodel report the call cost, in
		// the provider's currency (usually USD); 0 when not reported.
		Cost float64 `json:"cost"`
	} `json:"usage"`
}

// Decide asks model the questions about input. Every question is answered
// or refused, or Decide returns an error. A refusal is an answer: see
// Answer.Refused.
//
// The call has one time budget (Client.Timeout). It is retried once, if at
// least a second of the budget is left, after a 5xx, a 429, or a connection
// that was reset or closed early; nothing else is retried. If ctx ends,
// Decide returns ctx.Err(); every other error is an *Error.
func (c *Client) Decide(ctx context.Context, model, input string, qs []Question) (*Result, error) {
	asked, err := check(qs)
	if err != nil {
		return nil, &Error{Class: ClassMalformed, Msg: err.Error(), Err: err}
	}
	body, err := json.Marshal(request{Model: model, Input: input, Questions: asked})
	if err != nil {
		return nil, &Error{Class: ClassMalformed, Msg: "encoding the request: " + err.Error(), Err: err}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	budget, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for attempt := 1; ; attempt++ {
		res, retry, err := c.attempt(budget, model, body, asked)
		if err == nil {
			return res, nil
		}
		var de *Error
		if !errors.As(err, &de) {
			// The budget or the caller's context ended mid-attempt.
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, &Error{Class: ClassTimeout, Msg: "timed out after " + timeout.String(), Err: context.DeadlineExceeded}
		}
		if !retry || attempt > 1 || left(budget) < retryMinBudget {
			return nil, de
		}
		timer := time.NewTimer(retryDelay)
		select {
		case <-timer.C:
		case <-budget.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, de
		}
	}
}

// left is how much of ctx's time is left.
func left(ctx context.Context) time.Duration {
	dl, ok := ctx.Deadline()
	if !ok {
		return math.MaxInt64
	}
	return time.Until(dl)
}

// check returns qs with the default type filled in, or an error if the
// answers couldn't be matched to them.
func check(qs []Question) ([]Question, error) {
	out := make([]Question, len(qs))
	seen := make(map[string]bool, len(qs))
	for i, q := range qs {
		if q.Type == "" {
			q.Type = typePredicate
		}
		switch {
		case q.Name == "":
			return nil, fmt.Errorf("question %d has no name", i+1)
		case seen[q.Name]:
			return nil, fmt.Errorf("question name %q used twice", q.Name)
		}
		seen[q.Name] = true
		out[i] = q
	}
	return out, nil
}

// attempt makes one call. If the budget or the caller's context ends, the
// error is not an *Error. retry reports whether the failure is one worth
// retrying.
func (c *Client) attempt(ctx context.Context, model string, body []byte, asked []Question) (res *Result, retry bool, err error) {
	release, err := c.Limiter.Acquire(ctx, c.Provider, model, nil)
	if err != nil {
		return nil, false, err
	}
	defer release()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.BaseURL, "/")+"/decisions", bytes.NewReader(body))
	if err != nil {
		return nil, false, &Error{Class: ClassHTTP, Msg: "bad request: " + err.Error(), Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	for k, vs := range c.Header {
		req.Header.Del(k)
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, connFailure(err), transportError(ctx, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode/100 != 2 {
		// The status says enough; a body that broke off doesn't matter.
		return nil, resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests, statusError(resp.StatusCode, b)
	}
	if err != nil {
		return nil, connFailure(err), transportError(ctx, err)
	}
	res, err = parse(b, asked)
	if err != nil {
		return nil, false, &Error{Class: ClassMalformed, Status: resp.StatusCode, Msg: err.Error(), Err: err}
	}
	return res, false, nil
}

// transportError wraps err, a failure to send the request or read the
// response, unless ctx ended, when it returns ctx's error.
func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	inner := err
	var ue *url.Error
	if errors.As(err, &ue) {
		inner = ue.Err
	}
	return &Error{Class: ClassHTTP, Msg: "request failed: " + inner.Error(), Err: err}
}

// connFailure reports whether err is a connection that was reset or closed
// before a whole response came.
func connFailure(err error) bool {
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// statusError classifies a failing status; body is the start of the
// response body.
func statusError(status int, body []byte) *Error {
	class := ClassHTTP
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		class = ClassAuth
	case http.StatusNotFound, http.StatusBadRequest:
		class = ClassUnsupported
	case http.StatusTooManyRequests:
		class = ClassRateLimited
	}
	msg := fmt.Sprintf("HTTP %d", status)
	if s := snippet(body); s != "" {
		msg += ": " + s
	}
	return &Error{Class: class, Status: status, Msg: msg}
}

// snippet is the first bytes of body as one line of text.
func snippet(body []byte) string {
	if len(body) > maxSnippet {
		body = body[:maxSnippet]
	}
	return strings.Join(strings.Fields(strings.ToValidUTF8(string(body), "")), " ")
}

// parse reads a response body and checks it against the questions asked.
func parse(body []byte, asked []Question) (*Result, error) {
	var w response
	if err := json.Unmarshal(body, &w); err != nil {
		return nil, fmt.Errorf("unreadable JSON: %w", err)
	}
	index := make(map[string]int, len(asked))
	for i, q := range asked {
		index[q.Name] = i
	}
	answers := make([]Answer, len(asked))
	got := make([]bool, len(asked))
	for _, a := range w.Answers {
		i, ok := index[a.Name]
		switch {
		case !ok:
			return nil, fmt.Errorf("answer to unknown question %q", a.Name)
		case got[i]:
			return nil, fmt.Errorf("question %q answered twice", a.Name)
		}
		got[i] = true
		out := Answer{Name: a.Name, Type: a.Type}
		switch {
		case a.Type == typeRefusal:
			out.Refused = true
		case a.Type != asked[i].Type:
			return nil, fmt.Errorf("question %q: answer is a %q, want %q", a.Name, a.Type, asked[i].Type)
		case a.Type == typePredicate:
			if a.Probability == nil {
				return nil, fmt.Errorf("question %q: no probability", a.Name)
			}
			if !validProbability(*a.Probability) {
				return nil, fmt.Errorf("question %q: probability %v is not between 0 and 1", a.Name, *a.Probability)
			}
			out.Probability = *a.Probability
		}
		answers[i] = out
	}
	for i, ok := range got {
		if !ok {
			return nil, fmt.Errorf("question %q not answered", asked[i].Name)
		}
	}
	return &Result{
		Answers:     answers,
		Model:       w.Model,
		InputTokens: int(w.Usage.InputTokens),
		Cost:        w.Usage.Cost,
		Body:        json.RawMessage(body),
	}, nil
}

// validProbability reports whether p is a number from 0 to 1.
func validProbability(p float64) bool {
	return !math.IsNaN(p) && p >= 0 && p <= 1
}
