//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

static void setPageZoom(double factor) {
	dispatch_async(dispatch_get_main_queue(), ^{
		if (@available(macOS 11.0, *)) {
			for (NSWindow *window in [NSApp windows]) {
				for (NSView *view in [[window contentView] subviews]) {
					if ([view isKindOfClass:[WKWebView class]]) {
						[(WKWebView *)view setPageZoom:factor];
					}
				}
			}
		}
	});
}
*/
import "C"

// The web view exists before its first page and keeps its zoom across pages,
// so the first frame is already the right size.
const zoomBeforeFirstPage = true

// setWebViewZoom uses the web view's own zoom rather than scaling the page:
// inside a page scaled with CSS, menus placed at measured positions land away
// from their button.
func (a *DesktopApp) setWebViewZoom(percent int) {
	C.setPageZoom(C.double(float64(percent) / 100))
}
