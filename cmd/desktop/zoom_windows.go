//go:build windows

package main

// Wails can set WebView2's zoom only when it starts. After a change the page
// scales itself by the difference until the next start
// (web/src/utils/desktop-zoom.ts): it gets that from an event, and from its
// address when it loads.
func (a *DesktopApp) setWebViewZoom(percent int) {
	a.execJS(zoomScript(a.pageZoom(percent)))
}
