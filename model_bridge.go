package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tolatolatop/devport/internal/engine"
)

const deepSeekURL = "https://api.deepseek.com/chat/completions"

// The provider receives only API-submitted text and a bounded history. Never
// forward headers, URLs, system instructions, tool declarations or runtime
// context supplied by the sandbox. A RoundTripper cannot follow redirects.
func (a *App) complete(ctx context.Context, s *modelSession, text string) string {
	lines := append(s.history, chatLine{"user", text})
	payload := object{"messages": lines, "model": s.Model, "stream": false, "max_tokens": 512, "thinking": object{"type": "disabled"}}
	req, err := http.NewRequestWithContext(ctx, "POST", deepSeekURL, bytes.NewBufferString(encode(payload)))
	check(err)
	req.Header.Set("Authorization", "Bearer "+s.key)
	req.Header.Set("Content-Type", "application/json")
	transport := a.modelTransport
	if transport == nil {
		transport = http.DefaultTransport
	}
	res, err := transport.RoundTrip(req)
	require(err == nil, 502, "无法连接 DeepSeek API")
	defer res.Body.Close()
	switch res.StatusCode {
	case 401, 403:
		fail(502, "DeepSeek 拒绝了模型密钥，请检查授权")
	case 402:
		fail(502, "DeepSeek 账号额度不足")
	case 429:
		fail(429, "DeepSeek 请求过于频繁，请稍后再试")
	}
	require(res.StatusCode == 200, 502, fmt.Sprintf("DeepSeek 请求失败 (HTTP %d)", res.StatusCode))
	var reply struct {
		Choices []struct {
			Message chatLine
			Finish  string `json:"finish_reason"`
		}
	}
	require(json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply) == nil && len(reply.Choices) > 0, 502, "DeepSeek 返回格式错误")
	msg := reply.Choices[0].Message
	require(msg.Role == "assistant" && strings.TrimSpace(msg.Content) != "" && len(msg.Content) <= 32768 && !strings.Contains(msg.Content, s.key), 502, "未收到有效模型回复")
	require(reply.Choices[0].Finish == "stop", 502, "模型未正常结束或回复超过上限")
	return msg.Content
}

func acceptsTurn(r io.Reader, model, text string) bool {
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(r, 4<<20)))
	if err != nil {
		return false
	}
	defer req.Body.Close()
	if req.Method != "POST" || req.RequestURI != "/v1/chat/completions" || req.Host != "127.0.0.1:31809" {
		return false
	}
	var prompt struct {
		Model    string
		Stream   bool
		Messages []struct {
			Role    string
			Content json.RawMessage
		}
	}
	if json.NewDecoder(req.Body).Decode(&prompt) != nil || !prompt.Stream || prompt.Model != model {
		return false
	}
	for _, line := range prompt.Messages {
		var v string
		if line.Role == "user" && json.Unmarshal(line.Content, &v) == nil && v == text {
			return true
		}
	}
	return false
}

// DSH's OpenAI adapter expects a streaming response. Re-encode only the
// provider's verified assistant text as one delta followed by a stop frame.
func deliverText(p io.Writer, model, id, text string) error {
	event := func(delta object, finish any) string {
		body := object{"id": id, "model": model, "object": "chat.completion.chunk", "created": now(),
			"choices": []object{{"index": 0, "delta": delta, "finish_reason": finish}}}
		return "data: " + encode(body) + "\n\n"
	}
	body := event(object{"role": "assistant", "content": text}, nil) + event(object{}, "stop") + "data: [DONE]\n\n"
	_, err := fmt.Fprintf(p, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	return err
}

func (a *App) modelTurn(ctx context.Context, e *engine.Engine, id string, c dshClient, s *modelSession, requestID, text string, allowed func() bool) string {
	p, err := e.Exec(ctx, id, []string{"/devport-relay", "model"}, false)
	require(err == nil, 502, "无法打开模型通道")
	defer p.Close()
	stop := context.AfterFunc(ctx, func() { p.Close() })
	defer stop()
	p.Stderr = io.Discard
	p.SetDeadline(time.Now().Add(15 * time.Second))
	var ready [1]byte
	_, err = io.ReadFull(p, ready[:])
	require(err == nil && ready[0] == 1, 502, "模型通道未就绪")
	c.prompt(ctx, s.SessionID, requestID, text)
	require(acceptsTurn(p, s.Model, text), 502, "工作区未生成匹配的模型请求")
	deadline, _ := ctx.Deadline()
	p.SetDeadline(deadline)
	delivered := false
	defer func() {
		if !delivered {
			// A terminal error keeps the harness from retrying a billable call.
			_, _ = io.WriteString(p, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = p.CloseWrite()
		}
	}()
	must(allowed())
	answer := a.complete(ctx, s, text)
	// The owner may have logged out or shared the workspace during inference.
	must(allowed())
	require(deliverText(p, s.Model, requestID, answer) == nil, 502, "无法将模型回复送回工作区")
	delivered = true
	_ = p.CloseWrite()
	stored := c.wait(ctx, s, requestID)
	require(stored == answer, 502, "工作区回复与模型结果不一致")
	return stored
}
