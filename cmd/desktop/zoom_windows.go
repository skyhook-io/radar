//go:build windows

package main

// Wails can't change WebView2's zoom once it runs, so the page scales itself
// (web/src/utils/desktop-zoom.ts). It gets the zoom from its address when it
// loads and from an event when it changes.
func (a *DesktopApp) setWebViewZoom(percent int) {
	a.execJS(zoomScript(percent))
}
