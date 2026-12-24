package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

type dshClient struct {
	transport http.RoundTripper
	cookie    string
}

type object = map[string]any

// Use the same authenticated HTTP remotes as the DSH Web application. Only
// named operations below are available to the platform's message endpoint.
func (c dshClient) call(ctx context.Context, method string, request object, out any) {
	const origin = "http://127.0.0.1:3080"
	args := object{}
	if request != nil {
		args["request"] = request
	}
	payload := object{"type": "client-request", "rpcId": "dp-" + random(12), "method": method, "payload": object{"args": args}}
	req, err := http.NewRequestWithContext(ctx, "POST", origin+"/api/"+method, bytes.NewBufferString(encode(payload)))
	check(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Origin", origin)
	res, err := c.transport.RoundTrip(req)
	require(err == nil, 502, "无法连接 DeepSeek Harness")
	defer res.Body.Close()
	var reply struct {
		Result struct {
			OK    bool
			Value json.RawMessage
		}
	}
	require(res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&reply) == nil, 502, "工作区应用协议错误 "+method)
	require(reply.Result.OK, 502, "工作区应用拒绝请求 "+method)
	require(json.Unmarshal(reply.Result.Value, out) == nil, 502, "工作区应用格式错误 "+method)
}

func (c dshClient) configure(ctx context.Context, model string) string {
	var project struct{ Workspace struct{ WorkspaceID string } }
	c.call(ctx, "workspace/initializeDefault", nil, &project)
	require(project.Workspace.WorkspaceID != "", 502, "未找到默认项目")
	var session struct{ SessionID string }
	c.call(ctx, "session/create", object{"workspaceId": project.Workspace.WorkspaceID}, &session)
	require(session.SessionID != "", 502, "未能创建模型会话")
	var result struct {
		Selected struct{ Provider, Model string }
	}
	c.call(ctx, "session/selectModel", object{"sessionId": session.SessionID, "provider": "devport", "model": model}, &result)
	require(result.Selected.Provider == "devport" && result.Selected.Model == model, 502, "模型选择未生效")
	return session.SessionID
}

func (c dshClient) prompt(ctx context.Context, session, requestID, message string) {
	var receipt struct{ Accepted bool }
	c.call(ctx, "session/prompt", object{"sessionId": session, "requestId": requestID, "mode": "queue",
		"content": []object{{"type": "text", "text": message}}}, &receipt)
	require(receipt.Accepted, 502, "工作区会话未接受消息")
}

type sessionPage struct {
	Records []struct {
		Event struct {
			Type string
			Data json.RawMessage
		}
	}
}

// DSH reuses field names with different shapes across event types. Decode
// only the variants that identify the submitted and completed turn.
func (p sessionPage) answer(requestID, model string) (string, bool) {
	var matched bool
	var answer strings.Builder
	for _, record := range p.Records {
		e := record.Event
		switch e.Type {
		case "turn/start":
			matched = false
			answer.Reset()
		case "user/message":
			// DSH also emits runtime and time snapshots as user messages.
			// Only a submitted user prompt establishes a turn's identity.
			var data struct{ Source struct{ Kind, RPCID string } }
			if json.Unmarshal(e.Data, &data) != nil {
				matched = false
				continue
			}
			switch data.Source.Kind {
			case "runtime-context", "time-context":
				continue
			case "user":
				matched = data.Source.RPCID == requestID && requestID != ""
				answer.Reset()
			default:
				matched = false
			}
		case "assistant/message":
			if !matched {
				continue
			}
			var data struct {
				Message struct {
					Source  struct{ Provider, Model string }
					Content []struct{ Type, Text string }
				}
			}
			if json.Unmarshal(e.Data, &data) != nil {
				continue
			}
			m := data.Message
			if m.Source.Provider != "devport" || m.Source.Model != model {
				continue
			}
			for _, block := range m.Content {
				if block.Type == "text" {
					answer.WriteString(block.Text)
				}
			}
		case "turn/end":
			if matched {
				var data struct{ Reason struct{ Kind string } }
				require(json.Unmarshal(e.Data, &data) == nil && data.Reason.Kind == "completed" && answer.Len() > 0, 502, "工作区会话未正常完成")
				return answer.String(), true
			}
		}
	}
	return "", false
}

func (c dshClient) wait(ctx context.Context, s *modelSession, requestID string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	last := -1
	for {
		var cut struct{ AsOfSeq int }
		c.call(ctx, "session/projections", object{"sessionId": s.SessionID}, &cut)
		if cut.AsOfSeq != last {
			last = cut.AsOfSeq
			var page sessionPage
			c.call(ctx, "session/page", object{"address": object{"kind": "session", "sessionId": s.SessionID}, "throughSeq": last, "maxMessages": 8}, &page)
			if text, ok := page.answer(requestID, s.Model); ok {
				return text
			}
		}
		select {
		case <-ctx.Done():
			fail(504, "等待工作区写入回复超时")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
