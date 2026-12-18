//go:build darwin

package main

/*
#cgo LDFLAGS: -framework CoreGraphics

#include <CoreGraphics/CoreGraphics.h>

static void primaryDisplayBounds(int *width, int *height) {
	CGRect bounds = CGDisplayBounds(CGMainDisplayID());
	*width = (int)bounds.size.width;
	*height = (int)bounds.size.height;
}
*/
import "C"

// primaryScreenBounds returns the main macOS display's logical bounds via
// CoreGraphics (thread-safe and safe before AppKit/Wails initializes).
func primaryScreenBounds() (width, height int, isWorkArea bool) {
	var w, h C.int
	C.primaryDisplayBounds(&w, &h)
	return int(w), int(h), false
}
