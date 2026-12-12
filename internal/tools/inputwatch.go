package tools

// The middleware that brackets every tool call with an input sample.
//
// It exists because of one recurring misdiagnosis: a call returns something that does
// not match the screen, and the model decides the tool is broken, when in fact a person
// moved the mouse or switched a window while it was thinking. Telling those two apart
// is the difference between debugging a real bug and debugging the user's hand.
//
// Two reads per call, and nothing in between. No hook, no timer, no thread. See
// internal/watch for why the obvious implementations are rejected.

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/watch"
)

// noteUnexpectedInput is the line appended to a tool result when input arrived that
// this program did not send.
//
// It is appended to the text block rather than returned as an error. A person touching
// the mouse is not a failure — it is context the model needs in order to interpret a
// result it might otherwise think was wrong. Making it an error would stop the work
// over somebody reaching for their coffee.
//
// The wording is chosen to be actionable, not alarming: what was seen, when, and what
// to do about it. "12 unexpected inputs" would be a lie dressed as precision, because
// GetLastInputInfo cannot count. Windows of time is what it can support.
func noteUnexpectedInput(r watch.Report) string {
	if r.Empty() {
		return ""
	}
	var b strings.Builder
	if r.DuringCall > 0 {
		b.WriteString(fmt.Sprintf(
			"⚠ 这次调用执行期间检测到 %d 段预期外的输入（不是本程序发的）。", r.DuringCall))
		b.WriteString("结果可能对应的是一个已经变了的画面——先重新截图，再判断操作有没有生效。")
	} else {
		b.WriteString(fmt.Sprintf(
			"提示：距离上次调用后有 %d 段预期外的输入（不是本程序发的）。", r.Windows))
		b.WriteString("可能有人动过这台电脑。如果你接下来要基于画面操作，先截一张新图。")
	}
	if r.FirstAt != "" && r.LastAt != "" && r.FirstAt != r.LastAt {
		b.WriteString(fmt.Sprintf(" 时间 %s ~ %s。", r.FirstAt, r.LastAt))
	} else if r.FirstAt != "" {
		b.WriteString(fmt.Sprintf(" 时间 %s。", r.FirstAt))
	}
	if len(r.Path) > 0 {
		b.WriteString(" 指针大致走过 " + strings.Join(r.Path, " → ") + "。")
	}
	if r.PointerLocked {
		b.WriteString(" 期间指针没有移动——可能是键盘操作，也可能是游戏锁定了指针；这两个用现有接口分不出来。")
	}
	b.WriteString(" 详情见 unexpected_inputs 工具。")
	return b.String()
}

// inputWatchMiddleware brackets each tools/call with a sample on either side.
//
// It is middleware rather than a change in each of the twenty-two handlers because the
// behaviour has to be identical everywhere and there are twenty-two chances to forget.
// It only wraps tools/call: initialize and tools/list touch nothing, and sampling them
// would produce notes about calls that never acted.
func (s *Server) InputWatchMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" || s.Desktop == nil {
				return next(ctx, method, req)
			}
			name := toolNameOf(req)

			// "before": establishes what the world looked like as the call began.
			s.Watch.BeginCall(name, s.Desktop.SampleInput(name))

			res, err := next(ctx, method, req)

			// "after": the second sample is what turns two readings into a window.
			s.Watch.EndCall(name, s.Desktop.SampleInput(name))

			// Drain after both samples, so this call's own activity is included and the
			// next call starts from a clean slate.
			report := s.Watch.Drain()
			s.LastReport = report
			if note := noteUnexpectedInput(report); note != "" {
				appendNote(res, note)
				s.Logf("unexpected input around %s: %d window(s), %d during the call",
					name, report.Windows, report.DuringCall)
			}
			return res, err
		}
	}
}

// toolNameOf reads the tool name out of a tools/call request without depending on the
// request's concrete type, which differs between the SDK's client and server sides.
func toolNameOf(req mcp.Request) string {
	if req == nil {
		return "unknown"
	}
	if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil {
		return p.Name
	}
	return "unknown"
}

// appendNote adds a line to the text content of a tool result.
//
// The image block, if any, is left exactly where it was: a client that renders only
// the image must still get the image first, and a note prepended to it would be
// invisible to that client anyway.
func appendNote(res mcp.Result, note string) {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil {
		return
	}
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			if !strings.Contains(t.Text, note) {
				t.Text += "\n\n" + note
			}
			return
		}
	}
	// No text block to append to: add one, so the note is not lost.
	r.Content = append(r.Content, &mcp.TextContent{Text: note})
}
