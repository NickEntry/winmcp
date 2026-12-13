package tools

// Capturing one window instead of a display.
//
// A display capture is the right default: it is what a person sees, it works on a
// fullscreen game, and it needs no lookup. But when the thing to look at is one window
// among several, a display capture makes the model work out which part of the picture is
// which — and a window dragged over the target changes the picture without changing
// anything the model cares about.
//
// These two tools are that alternative. They are separate from screenshot rather than a
// parameter on it because the call is a different shape: a display capture names a
// monitor, a window capture names a window that has to be found first.

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/platform"
)

// ListWindowsIn filters the window list.
type ListWindowsIn struct {
	// Title filters by a case-insensitive substring of the window title.
	Title string `json:"title,omitempty" jsonschema:"only windows whose title contains this, case-insensitive"`
	// App filters by a case-insensitive substring of the executable name, e.g. \"msedge\".
	App string `json:"app,omitempty" jsonschema:"only windows whose owning executable contains this, case-insensitive"`
	// IncludeHidden includes minimised and cloaked windows, which capture as blank.
	IncludeHidden bool `json:"include_hidden,omitempty" jsonschema:"also list minimised and DWM-cloaked windows. They are listed by default too; this flag is kept for callers that filter on it"`
}

// ListWindowsOut is the window list.
type ListWindowsOut struct {
	Windows []platform.Window `json:"windows"`
	Count   int               `json:"count"`
	Note    string            `json:"note,omitempty"`
}

// ListWindows lists the top-level windows that can be captured on their own.
func (s *Server) ListWindows(ctx context.Context, _ *mcp.CallToolRequest, in ListWindowsIn) (*mcp.CallToolResult, ListWindowsOut, error) {
	ws, err := s.Desktop.Windows(ctx)
	if err != nil {
		return nil, ListWindowsOut{}, err
	}
	out := make([]platform.Window, 0, len(ws))
	for _, w := range ws {
		if !matchesFold(w.Title, in.Title) || !matchesFold(w.AppName, in.App) {
			continue
		}
		out = append(out, w)
	}
	res := ListWindowsOut{Windows: out, Count: len(out)}
	if len(out) == 0 && len(ws) > 0 {
		// An empty result after a filter is not the same as no windows at all, and a
		// model that cannot tell them apart will conclude the machine is empty.
		res.Note = fmt.Sprintf("%d windows exist but none matched the filter; drop title/app to see them all", len(ws))
	}
	if len(ws) == 0 {
		res.Note = "no capturable windows were found"
	}
	return nil, res, nil
}

// matchesFold reports whether s contains sub, case-insensitively. An empty sub matches.
func matchesFold(s, sub string) bool {
	if sub == "" {
		return true
	}
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// ScreenshotWindowIn selects a window and how to render it.
type ScreenshotWindowIn struct {
	CaptureFrames
	// ID is the window handle from list_windows. Required.
	ID uint64 `json:"id" jsonschema:"the window id from list_windows. Handles are only valid while the window lives, so list first if it fails"`
	// Downscale is the longest edge of the returned image; omit for the configured
	// default, 0 for native size.
	Downscale *int `json:"downscale,omitempty" jsonschema:"longest edge of the returned image; omit for the configured default, 0 for native size"`
	// Scale is the fraction of the window's own size, matching screenshot's parameter.
	//
	// It exists so the two capture tools can be made to agree. Without it a caller that
	// set 1/2 for screenshots got a window capture at full size, and a coordinate carried
	// from one picture to the other was wrong by the ratio.
	Scale *string `json:"scale,omitempty" jsonschema:"fraction of the window's own size: \"1\", \"3/4\", \"1/2\" or \"1/4\". Matches screenshot's scale, so two captures can be compared without remembering which was shrunk how much"`
}

// ScreenshotWindowOut describes the capture.
type ScreenshotWindowOut struct {
	Window       string  `json:"window"`
	WindowID     uint64  `json:"window_id"`
	ImageWidth   int     `json:"image_width"`
	ImageHeight  int     `json:"image_height"`
	NativeWidth  int     `json:"native_width"`
	NativeHeight int     `json:"native_height"`
	Scale        float64 `json:"scale"`
	// ScreenX/ScreenY is where the window's top-left is on the virtual screen, so a
	// model coordinate can be turned into a screen pixel by adding it.
	ScreenX int    `json:"screen_x"`
	ScreenY int    `json:"screen_y"`
	Backend string `json:"backend"`
	Note    string `json:"note,omitempty"`
	// Warning is set when the frame looked like a failed capture.
	Warning string `json:"warning,omitempty"`
}

// windowByID finds a window in the current list.
//
// The capture needs the window's size before it can decide how much to shrink, and the
// only way to know that is to look it up. Doing it here also means a dead handle is
// reported before any capture work starts.
func (s *Server) windowByID(ctx context.Context, id uint64) (platform.Window, error) {
	wins, err := s.Desktop.Windows(ctx)
	if err != nil {
		return platform.Window{}, err
	}
	for _, w := range wins {
		if w.ID == id {
			return w, nil
		}
	}
	return platform.Window{}, fmt.Errorf("window %#x is not in the list any more (handles are only valid while the window lives; list windows again)", id)
}

// ScreenshotWindow captures one window.
func (s *Server) ScreenshotWindow(ctx context.Context, _ *mcp.CallToolRequest, in ScreenshotWindowIn) (*mcp.CallToolResult, ScreenshotWindowOut, error) {
	if in.ID == 0 {
		return nil, ScreenshotWindowOut{}, fmt.Errorf("id is required; call list_windows to get one")
	}
	// The same resolution rules as screenshot, because two tools that disagree about how
	// much to shrink produce two pictures at different pixel densities. A caller moving
	// between them then has to remember which is which, and the one time it forgets every
	// coordinate is off by the ratio.
	//
	// This was the actual bug behind "window captures are off by a mile": screenshot
	// honoured the configured scale and this did not, so on a 1/2 configuration the
	// display capture came back at 960x540 and the window capture at 1266x853.
	cfg := s.settings()
	win, err := s.windowByID(ctx, in.ID)
	if err != nil {
		return nil, ScreenshotWindowOut{}, err
	}

	maxEdge := 0
	switch {
	case in.Downscale != nil:
		maxEdge = *in.Downscale
	case in.Scale != nil:
		sc, err := platform.ParseScale(*in.Scale)
		if err != nil {
			return nil, ScreenshotWindowOut{}, err
		}
		maxEdge = sc.LongEdge(win.W, win.H)
	case cfg.Scale != "":
		if sc, err := platform.ParseScale(cfg.Scale); err == nil {
			// A fraction of the WINDOW, not of the screen: the window is the picture.
			maxEdge = sc.LongEdge(win.W, win.H)
		} else {
			maxEdge = cfg.Downscale
		}
	default:
		maxEdge = cfg.Downscale
	}
	if maxEdge < 0 {
		return nil, ScreenshotWindowOut{}, fmt.Errorf("downscale=%d is negative; pass 0 for native size or a positive longest edge", maxEdge)
	}

	shot, err := s.Desktop.CaptureWindow(ctx, platform.WindowCaptureRequest{ID: in.ID, MaxEdge: maxEdge})
	if err != nil {
		return nil, ScreenshotWindowOut{}, err
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, shot.Image); err != nil {
		return nil, ScreenshotWindowOut{}, fmt.Errorf("encoding the capture as PNG: %w", err)
	}
	s.rememberPlan(shot.Plan)

	scale := 1.0
	if shot.NativeWidth > 0 {
		scale = float64(shot.Width) / float64(shot.NativeWidth)
	}
	out := ScreenshotWindowOut{
		Window:       shot.MonitorName,
		WindowID:     in.ID,
		ImageWidth:   shot.Width,
		ImageHeight:  shot.Height,
		NativeWidth:  shot.NativeWidth,
		NativeHeight: shot.NativeHeight,
		Scale:        scale,
		ScreenX:      shot.Bounds[0],
		ScreenY:      shot.Bounds[1],
		Backend:      string(shot.Backend),
		Note:         shot.Note,
	}
	if shot.Uniform {
		out.Warning = "every pixel is identical, so this capture produced nothing. The likely causes: " +
			"the application is in EXCLUSIVE fullscreen and renders to a swapchain PrintWindow cannot see, " +
			"or the window is cloaked (a background UWP app, another virtual desktop). A game in windowed " +
			"or borderless mode captures fine. Use screenshot on the display instead. Do not click based on this image."
	}

	summary := fmt.Sprintf("%s · 本图 %dx%d · 窗口在屏幕 (%d,%d) 起 · scale %.3f · 后端 %s",
		shot.MonitorName, shot.Width, shot.Height, shot.Bounds[0], shot.Bounds[1], scale, shot.Backend)

	// The coordinates, spelled out rather than left as an addition to perform.
	//
	// A summary that says "screen = (224 + x, 104 + y)" asks the caller to do arithmetic
	// with two numbers from two different places, and a caller that skips it — or applies
	// it twice — lands somewhere plausible and wrong. Giving the finished numbers removes
	// the chance.
	ox, oy := shot.Bounds[0], shot.Bounds[1]
	summary += fmt.Sprintf("\n坐标：图上的 (x,y) 就是屏幕 (%d+x, %d+y)。中心点是屏幕 (%d,%d)。",
		ox, oy, ox+shot.Width/2, oy+shot.Height/2)
	summary += "\n**这张图的坐标只对这张图有效。** 它和 screenshot 的坐标系不是一回事：" +
		"screenshot 的原点是屏幕左上角，这张的原点是窗口左上角。" +
		"用 mouse_* 时要么加窗口原点后传 coord_space=\"screen\"，要么先调一次 screenshot 让默认坐标空间回到全屏。"
	if shot.Note != "" {
		summary += "\n" + shot.Note
	}
	if out.Warning != "" {
		summary += "\nWARNING: " + out.Warning
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.ImageContent{MIMEType: "image/png", Data: buf.Bytes()},
			&mcp.TextContent{Text: summary},
		},
	}, out, nil
}
