//go:build linux && !dev && !production

package main

// Without Wails' build tags there is no web view, and GTK may not be installed:
// plain go vet, go test and Wails' bindings step.
func (a *DesktopApp) setWebViewZoom(int) {}
