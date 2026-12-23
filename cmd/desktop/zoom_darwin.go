//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework WebKit

#import <Cocoa/Cocoa.h>
#import <WebKit/WebKit.h>

static void setPageZoom(double factor) {
	dispatch_async(dispatch_get_main_queue(), ^{
		for (NSWindow *window in [NSApp windows]) {
			for (NSView *view in [[window contentView] subviews]) {
				if ([view isKindOfClass:[WKWebView class]]) {
					[(WKWebView *)view setPageZoom:factor];
				}
			}
		}
	});
}
*/
import "C"

// setWebViewZoom uses WKWebView's own zoom, which lasts across pages.
func (a *DesktopApp) setWebViewZoom(percent int) {
	C.setPageZoom(C.double(float64(percent) / 100))
}
