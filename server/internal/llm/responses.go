package llm

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// Some endpoints (Bedrock) refuse reasoning together with function tools on
// /chat/completions and only allow it on /responses. The functions here
// translate a Request to that API and read its stream back into a Result.
// Reasoning items aren't sent back on later turns: the history is rebuilt
// statelessly from messages (store=false).

func responsesBody(req Request) ([]byte, error) {
	var input []map[string]any
	for _, m := range req.Messages {
		switch m.Role {
		case "tool":
			input = append(input, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Content})
		case "assistant":
			if m.Content != "" {
				input = append(input, map[string]any{"role": "assistant", "content": m.Content})
			}
			for _, tc := range m.ToolCalls {
				input = append(input, map[string]any{"type": "function_call", "call_id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
			}
		default:
			input = append(input, map[string]any{"role": m.Role, "content": m.Content})
		}
	}
	body := map[string]any{"model": req.Model, "input": input, "stream": true, "store": false}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "name": t.Function.Name, "description": t.Function.Description, "parameters": t.Function.Parameters})
		}
		body["tools"] = tools
		if req.ToolChoice != "" {
			body["tool_choice"] = req.ToolChoice
		}
	}
	if req.ReasoningEffort != "" {
		body["reasoning"] = map[string]any{"effort": req.ReasoningEffort}
	}
	if req.MaxTokens > 0 {
		body["max_output_tokens"] = req.MaxTokens
	}
	return json.Marshal(body)
}

type responsesEvent struct {
	Type        string `json:"type"`
	Delta       string `json:"delta"`
	OutputIndex int    `json:"output_index"`
	Item        struct {
		Type      string `json:"type"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"item"`
	Response struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Usage  *struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
			TotalTokens  int64 `json:"total_tokens"`
		} `json:"usage"`
		Error      json.RawMessage `json:"error"`
		Incomplete *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
	} `json:"response"`
	Error   json.RawMessage `json:"error"`
	Message string          `json:"message"`
}

func readResponsesStream(r io.Reader, h Handler, start time.Time, w *watch) (*Result, error) {
	var res Result
	var text, reasoning strings.Builder
	calls := map[int]*ToolCall{}
	var firstToken, lastToken time.Time
	token := func() {
		lastToken = time.Now()
		if firstToken.IsZero() {
			firstToken = lastToken
		}
		w.token()
	}
	call := func(i int) *ToolCall {
		c := calls[i]
		if c == nil {
			c = &ToolCall{Type: "function"}
			calls[i] = c
		}
		return c
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	done, sawID := false, false
	for !done && sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var e responsesEvent
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return nil, fmt.Errorf("bad stream chunk: %w", err)
		}
		switch e.Type {
		case "response.created", "response.in_progress":
			if e.Response.ID != "" && !sawID {
				sawID = true
				if h.ID != nil {
					h.ID(e.Response.ID)
				}
			}
		case "response.output_text.delta":
			token()
			text.WriteString(e.Delta)
			if h.Text != nil && e.Delta != "" {
				h.Text(e.Delta)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			token()
			reasoning.WriteString(e.Delta)
			if h.Reasoning != nil && e.Delta != "" {
				h.Reasoning(e.Delta)
			}
		case "response.output_item.added":
			if e.Item.Type == "function_call" {
				token()
				c := call(e.OutputIndex)
				c.ID, c.Function.Name = e.Item.CallID, e.Item.Name
			}
		case "response.function_call_arguments.delta":
			token()
			call(e.OutputIndex).Function.Arguments += e.Delta
		case "response.output_item.done":
			if e.Item.Type == "function_call" {
				c := call(e.OutputIndex)
				if e.Item.CallID != "" {
					c.ID = e.Item.CallID
				}
				if e.Item.Name != "" {
					c.Function.Name = e.Item.Name
				}
				if e.Item.Arguments != "" {
					c.Function.Arguments = e.Item.Arguments
				}
			}
		case "response.completed", "response.incomplete":
			if u := e.Response.Usage; u != nil {
				res.Usage = &Usage{PromptTokens: u.InputTokens, CompletionTokens: u.OutputTokens, TotalTokens: u.TotalTokens}
			}
			res.FinishReason = "stop"
			if e.Response.Incomplete != nil {
				res.FinishReason = "length"
			}
			done = true
		case "response.failed":
			return nil, &APIError{Message: errorMessage([]byte(`{"error":` + string(orNull(e.Response.Error)) + `}`))}
		case "error":
			if len(e.Error) > 0 {
				return nil, &APIError{Message: errorMessage([]byte(data))}
			}
			return nil, &APIError{Message: e.Message}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !done {
		return nil, io.ErrUnexpectedEOF
	}

	res.Text, res.Reasoning = text.String(), reasoning.String()
	res.Metrics = metrics(start, firstToken, lastToken, res.Usage, nil)
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for n, i := range idx {
		c := *calls[i]
		if c.ID == "" {
			c.ID = fmt.Sprintf("call_%d", n)
		}
		if c.Function.Arguments == "" {
			c.Function.Arguments = "{}"
		}
		res.ToolCalls = append(res.ToolCalls, c)
	}
	if len(res.ToolCalls) > 0 && res.FinishReason == "stop" {
		res.FinishReason = "tool_calls"
	}
	return &res, nil
}

func orNull(b json.RawMessage) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return b
}
