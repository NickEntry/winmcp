package tools

// Capturing a short burst of frames around an action.
//
// # The problem it solves
//
// Some feedback exists for less than a second: a toast that appears when a long press
// starts, a highlight that flashes when a control becomes valid, a prompt that says why a
// button did nothing. A screenshot taken after the action has finished misses all of it,
// and the model concludes the action did nothing — when in fact it did something and the
// evidence had already faded.
//
// That is a specific and recurring failure. "I clicked and nothing happened" is often "I
// clicked, something appeared, and I looked one second too late".
//
// # Why it is a parameter and not a tool
//
// The frames only mean anything next to the action that caused them. A separate
// capture_frames tool would need the caller to run the action and the capture at the same
// time, which is not something one caller can do. As a parameter it is part of the action:
// the burst starts before the input goes out and stops when it returns.
//
// # Why it is off by default
//
// Every frame is a separate image with its own token cost, and most actions do not need
// them. Turning it on for every click would make an ordinary session several times more
// expensive to read and no more informative.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/platform"
)

// Frame capture defaults and bounds.
const (
	// DefaultFrameEdge is the longest edge of a captured frame.
	//
	// Small on purpose: these are for spotting that something changed, not for reading
	// it. 640 is enough to see a highlight or a toast appear, and ten of them stay
	// readable.
	DefaultFrameEdge = 640
	// DefaultFrameIntervalMs is the gap between frames.
	//
	// 100ms is ten frames a second, which catches anything that lasts more than a blink
	// without producing a wall of near-identical images.
	DefaultFrameIntervalMs = 100
	// DefaultFrameCount is how many frames a burst takes when the caller does not say.
	//
	// Ten frames at 100ms is one second of coverage: long enough for a fade, a toast, or
	// a control becoming valid, short enough to read as a sequence rather than a video.
	DefaultFrameCount = 10
	// MaxFrames bounds one burst. Twenty frames at 100ms is two seconds, which is past
	// any transient prompt and still a readable number of images.
	MaxFrames = 20
	// MaxFrameIntervalMs bounds the spacing, so a burst cannot hold a call open for a
	// minute.
	MaxFrameIntervalMs = 5000
)

// CaptureFrames is embedded in every action tool's input, so the parameter appears in the
// schema a model reads.
//
// It is a struct rather than three fields repeated fourteen times because the three only
// mean anything together, and a tool that grew one of them without the others would be a
// bug nobody notices: the burst would run with a default interval the caller never chose.
//
// Nothing here is read by the handler. The middleware reads the same names off the raw
// arguments, which is what makes one parameter serve every tool without fourteen chances
// to forget it.
type CaptureFrames struct {
	// Frames is how many frames to take. 0 is off, which is the default.
	//
	// The field is not named CaptureFrames even though the JSON key is: a field with the
	// same name as its own struct does not get promoted into the schema, so the parameter
	// silently vanished from every tool while the other two appeared. A model cannot ask
	// for something the schema does not list.
	Frames int `json:"capture_frames,omitempty" jsonschema:"take a short burst of low-resolution frames around this action, so feedback that lasts under a second can be seen. DEFAULT 0 (off); recommended 10 frames at 100ms. Use it when a button seems to do nothing, when a prompt flashes, or when testing a long press — a single screenshot taken afterwards misses all of those. The count and interval are honoured exactly, so 10 frames at 100ms costs about a second"`
	// CaptureIntervalMs is the gap between frames.
	CaptureIntervalMs int `json:"capture_interval_ms,omitempty" jsonschema:"gap between captured frames in milliseconds; omit for 100. Ten frames a second catches anything lasting more than a blink"`
	// CaptureMaxEdge is the longest edge of each frame.
	CaptureMaxEdge int `json:"capture_max_edge,omitempty" jsonschema:"longest edge of each captured frame in pixels; omit for 640. These are for spotting that something changed, not for reading it"`
}

// frameRequest is what a caller asked for, parsed out of the tool arguments.
type frameRequest struct {
	Frames     int
	IntervalMs int
	MaxEdge    int
}

// zero reports whether no burst was asked for.
func (f frameRequest) zero() bool { return f.Frames <= 0 }

// frameRequestFrom reads the capture parameters out of a tools/call request.
//
// They are read from the raw arguments rather than from each tool's input struct, because
// the parameter is shared by every action tool and threading it through fourteen handlers
// would be fourteen chances to forget one. The struct fields exist so a model can see the
// parameter in the schema; this is where it is honoured.
func frameRequestFrom(req mcp.Request) frameRequest {
	if req == nil {
		return frameRequest{}
	}
	params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
	if !ok || params == nil || len(params.Arguments) == 0 {
		return frameRequest{}
	}
	var raw struct {
		CaptureFrames     int `json:"capture_frames"`
		CaptureIntervalMs int `json:"capture_interval_ms"`
		CaptureMaxEdge    int `json:"capture_max_edge"`
	}
	if err := json.Unmarshal(params.Arguments, &raw); err != nil {
		// A malformed argument list is the tool's own problem and will be reported by the
		// tool. Nothing to capture, and nothing to add to the error.
		return frameRequest{}
	}
	f := frameRequest{
		Frames:     raw.CaptureFrames,
		IntervalMs: raw.CaptureIntervalMs,
		MaxEdge:    raw.CaptureMaxEdge,
	}
	// "capture_frames": 0 means off, which is the default. A caller who wants frames but
	// does not say how many gets the recommended burst rather than a surprise minimum.
	if f.Frames < 0 {
		f.Frames = DefaultFrameCount
	}
	if f.IntervalMs <= 0 {
		f.IntervalMs = DefaultFrameIntervalMs
	}
	if f.IntervalMs > MaxFrameIntervalMs {
		f.IntervalMs = MaxFrameIntervalMs
	}
	if f.MaxEdge <= 0 {
		f.MaxEdge = DefaultFrameEdge
	}
	if f.Frames > MaxFrames {
		f.Frames = MaxFrames
	}
	return f
}

// capturedFrame is one frame of a burst.
type capturedFrame struct {
	PNG    []byte
	Width  int
	Height int
	Note   string
	// Err is set when this frame could not be taken, so a burst that partly failed says
	// so rather than looking shorter than it was.
	Err error
}

// captureBurst takes exactly the frames that were asked for.
//
// It runs alongside the action and keeps going after the action returns, because most of
// what a burst is for happens AFTER the input lands: a fade, a toast, a control turning
// valid. Stopping when the action returned was the first design, and on a real machine it
// produced three frames from a request of six — the action was faster than the burst, and
// the interesting part had not happened yet.
//
// So the count and the interval are honoured exactly. A caller who asks for ten frames at
// 100ms waits about a second and gets ten frames; that is the trade, and it is the
// caller's to make by choosing the numbers.
func (s *Server) captureBurst(ctx context.Context, spec frameRequest) []capturedFrame {
	if spec.zero() || s.Desktop == nil {
		return nil
	}
	out := make([]capturedFrame, 0, spec.Frames)
	ticker := newInterval(spec.IntervalMs)
	defer ticker.Stop()

	for i := 0; i < spec.Frames; i++ {
		// The first frame is taken immediately: it is the "before" picture, and waiting an
		// interval for it would mean the action had already happened.
		if i > 0 {
			select {
			case <-ctx.Done():
				return out
			case <-ticker.C:
			}
		}
		shot, err := s.Desktop.Capture(ctx, platform.CaptureRequest{
			MonitorIndex: -1,
			MaxEdge:      spec.MaxEdge,
			Backend:      "auto",
		})
		if err != nil {
			out = append(out, capturedFrame{Err: err})
			continue
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, shot.Image); err != nil {
			out = append(out, capturedFrame{Err: err})
			continue
		}
		out = append(out, capturedFrame{
			PNG:    buf.Bytes(),
			Width:  shot.Width,
			Height: shot.Height,
			Note:   shot.Note,
		})
	}
	return out
}

// frameCaptureMiddleware appends a burst of frames to an action's result.
//
// It sits in the middleware rather than in each handler for the same reason the input
// sampler does: the behaviour has to be identical for every action tool, and there are
// fourteen of them.
func (s *Server) FrameCaptureMiddleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			spec := frameRequestFrom(req)
			if spec.zero() || method != "tools/call" {
				return next(ctx, method, req)
			}

			// The burst runs alongside the action and keeps going after it returns: most
			// of what it is for happens after the input lands.
			var frames []capturedFrame
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				frames = s.captureBurst(ctx, spec)
			}()

			res, err := next(ctx, method, req)
			wg.Wait()

			appendFrames(res, frames, spec)
			s.Logf("captured %d frame(s) around the action at %dms intervals", len(frames), spec.IntervalMs)
			return res, err
		}
	}
}

// appendFrames adds the burst to a tool result.
//
// The images go after any existing ones and before the text, so a client that renders
// only the first image still shows the action's own result rather than a frame from
// halfway through it.
func appendFrames(res mcp.Result, frames []capturedFrame, spec frameRequest) {
	r, ok := res.(*mcp.CallToolResult)
	if !ok || r == nil || len(frames) == 0 {
		return
	}

	images := make([]mcp.Content, 0, len(frames))
	failed := 0
	for _, f := range frames {
		if f.Err != nil {
			failed++
			continue
		}
		images = append(images, &mcp.ImageContent{MIMEType: "image/png", Data: f.PNG})
	}
	if len(images) == 0 {
		return
	}

	// Insert before the trailing text block, or append when there is none.
	at := len(r.Content)
	for i, c := range r.Content {
		if _, isText := c.(*mcp.TextContent); isText {
			at = i
			break
		}
	}
	rest := append([]mcp.Content(nil), r.Content[at:]...)
	r.Content = append(r.Content[:at], images...)
	r.Content = append(r.Content, rest...)

	summary := fmt.Sprintf("\n\n以上 %d 张是这次操作前后连续抓的低清帧（间隔 %dms，长边 %d）。"+
		"它们是为了看见只存在一瞬间的反馈——按钮高亮、提示条、状态变化。",
		len(images), spec.IntervalMs, spec.MaxEdge)
	if failed > 0 {
		summary += fmt.Sprintf(" 其中 %d 帧没抓成。", failed)
	}
	// Attach the note to the text block the tool produced, so a client that shows only
	// text still learns the frames exist.
	for i := len(r.Content) - 1; i >= 0; i-- {
		if t, ok := r.Content[i].(*mcp.TextContent); ok {
			t.Text += summary
			return
		}
	}
	r.Content = append(r.Content, &mcp.TextContent{Text: summary})
}

// newInterval is time.NewTicker, named so the capture loop reads as "wait for the next
// frame" rather than as ticker plumbing.
func newInterval(ms int) *time.Ticker {
	if ms <= 0 {
		ms = DefaultFrameIntervalMs
	}
	return time.NewTicker(time.Duration(ms) * time.Millisecond)
}

// imageOf is used by tests to inspect a frame without re-encoding.
func imageOf(f capturedFrame) (image.Image, error) {
	if f.Err != nil {
		return nil, f.Err
	}
	return png.Decode(bytes.NewReader(f.PNG))
}
