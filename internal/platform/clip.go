package platform

// Deciding whether a clip rectangle actually confines the pointer.
//
// This has no build tag because it is pure arithmetic, and because the three situations
// it distinguishes were all measured on real machines — a test that only runs on Windows
// would never have been written.

// clipRect mirrors RECT: left/top inclusive, right/bottom exclusive.
type winRect struct{ Left, Top, Right, Bottom int32 }

// isClipped reports whether a clip rectangle confines the pointer to less than the
// desktop.
//
// A clip equal to the desktop is no clip at all: the pointer can go anywhere, which is
// what a program that reads raw deltas without pinning looks like. It is compared per
// edge rather than by area, because a multi-monitor desktop has a non-zero origin and an
// area comparison would call the whole desktop a clip.
func isClipped(clip, desktop winRect) bool {
	return clip.Left > desktop.Left || clip.Top > desktop.Top ||
		clip.Right < desktop.Right || clip.Bottom < desktop.Bottom
}
