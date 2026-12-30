package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/internal/timeline"
)

// zoomTestApp is a Desktop started with the given zoom file. It records the
// zooms given to the web view and clicks the real View menu items.
type zoomTestApp struct {
	*DesktopApp
	t       *testing.T
	applied []int
}

func startZoomApp(t *testing.T, path string) *zoomTestApp {
	t.Helper()
	z := &zoomTestApp{DesktopApp: NewDesktopApp(nil, timeline.StoreConfig{}), t: t}
	z.setWindowTitle = func(string) {}
	z.applyZoom = func(percent int) { z.applied = append(z.applied, percent) }
	z.loadZoom(path)
	return z
}

func (z *zoomTestApp) click(label string) {
	z.t.Helper()
	findMenuItem(z.t, findSubmenu(z.t, createMenu(z.DesktopApp, "test", "linux"), "View"), label).Click(nil)
}

func zoomFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), desktopZoomFile)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestZoomSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".radar", desktopZoomFile)
	first := startZoomApp(t, path)
	first.click("Zoom In")
	first.click("Zoom In")
	if want := []int{110, 120}; !reflect.DeepEqual(first.applied, want) {
		t.Fatalf("applied = %v, want %v", first.applied, want)
	}
	if data, _ := os.ReadFile(path); string(data) != "120\n" {
		t.Fatalf("saved %q, want 120", data)
	}

	second := startZoomApp(t, path)
	if got := second.currentZoom(); got != 120 {
		t.Fatalf("zoom after a restart = %d, want 120", got)
	}
	second.click("Zoom Out")
	if want := []int{110}; !reflect.DeepEqual(second.applied, want) {
		t.Fatalf("applied after a restart = %v, want %v", second.applied, want)
	}
}

func TestStartupRestoresTheZoom(t *testing.T) {
	if pageScalesItself {
		t.Skip("WebView2 starts at the saved zoom, from the window options")
	}
	app := startZoomApp(t, zoomFile(t, "130"))
	app.srv = &server.Server{}
	app.startup(t.Context())
	t.Cleanup(stopNativeMouseMonitor)
	if want := []int{130}; !reflect.DeepEqual(app.applied, want) {
		t.Fatalf("applied at startup = %v, want %v", app.applied, want)
	}
}

func TestResetZoomForgetsIt(t *testing.T) {
	for _, saved := range []string{"150\n", "abc"} {
		path := zoomFile(t, saved)
		app := startZoomApp(t, path)
		app.click("Reset Zoom")
		if want := []int{100}; !reflect.DeepEqual(app.applied, want) {
			t.Errorf("%q: applied = %v, want %v", saved, app.applied, want)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%q: the file is still there (%v)", saved, err)
		}
	}
}

func TestZoomBackTo100ForgetsIt(t *testing.T) {
	path := zoomFile(t, "110\n")
	app := startZoomApp(t, path)
	app.click("Zoom Out")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the file is still there (%v)", err)
	}
}

func TestSavedZoomIsClamped(t *testing.T) {
	for content, want := range map[string]int{
		"150":                  150,
		" 130\n":               130,
		"500":                  200,
		"10":                   50,
		"0":                    50,
		"-5":                   50,
		"":                     100,
		"abc":                  100,
		"1.2":                  100,
		"99999999999999999999": 100,
	} {
		if got := savedZoom(zoomFile(t, content)); got != want {
			t.Errorf("savedZoom(%q) = %d, want %d", content, got, want)
		}
	}
	if got := savedZoom(filepath.Join(t.TempDir(), "missing")); got != 100 {
		t.Errorf("savedZoom without a file = %d, want 100", got)
	}
}

func TestZoomStopsAtLimits(t *testing.T) {
	for _, tc := range []struct {
		saved, click string
		want         []int
		wantFile     string
	}{
		{"200", "Zoom In", []int{200}, "200\n"},
		{"50", "Zoom Out", []int{50}, "50\n"},
		{"195", "Zoom In", []int{200}, "200\n"},
	} {
		path := zoomFile(t, tc.saved)
		app := startZoomApp(t, path)
		app.click(tc.click)
		if !reflect.DeepEqual(app.applied, tc.want) {
			t.Errorf("%s at %s: applied = %v, want %v", tc.click, tc.saved, app.applied, tc.want)
		}
		if data, _ := os.ReadFile(path); string(data) != tc.wantFile {
			t.Errorf("%s at %s: file = %q, want %q", tc.click, tc.saved, data, tc.wantFile)
		}
	}
}

// Menu clicks can arrive on separate goroutines.
func TestConcurrentZoomKeepsEveryStep(t *testing.T) {
	path := filepath.Join(t.TempDir(), desktopZoomFile)
	app := startZoomApp(t, path)
	in := findMenuItem(t, findSubmenu(t, createMenu(app.DesktopApp, "test", "linux"), "View"), "Zoom In")
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in.Click(nil)
		}()
	}
	wg.Wait()
	if got := savedZoom(path); got != 150 {
		t.Fatalf("zoom after five clicks = %d, want 150", got)
	}
}

func TestZoomWorksWhenItCannotBeSaved(t *testing.T) {
	notAFolder := zoomFile(t, "")
	for _, path := range []string{"", filepath.Join(notAFolder, desktopZoomFile)} {
		app := startZoomApp(t, path)
		app.click("Zoom In")
		app.click("Zoom In")
		app.click("Reset Zoom")
		if want := []int{110, 120, 100}; !reflect.DeepEqual(app.applied, want) {
			t.Errorf("path %q: applied = %v, want %v", path, app.applied, want)
		}
	}
}

// On Windows the web view keeps the zoom it started with, and every start and
// View → Reload goes through the start page, which carries the difference.
func TestStartPageCarriesTheZoomSinceTheStart(t *testing.T) {
	path := zoomFile(t, "160")
	app := startZoomApp(t, path)
	page := NewRedirectHandler("127.0.0.1:9521", "team-a", nil)
	target := func() string {
		rec := httptest.NewRecorder()
		page.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
		_, rest, _ := strings.Cut(rec.Body.String(), `window.location.replace("`)
		url, _, _ := strings.Cut(rest, `"`)
		return url
	}

	const base = "http://127.0.0.1:9521?namespace=team-a"
	if got := target(); got != base {
		t.Fatalf("where the web view zooms: %s, want %s", got, base)
	}
	page.zoom = func() float64 { return app.pageZoom(app.currentZoom()) }
	for _, tc := range []struct{ click, want string }{
		// 1 is sent too, so it replaces what the page remembers.
		{"", base + "#desktop-zoom=1"},
		{"Zoom Out", base + "#desktop-zoom=0.9375"},
		{"Reset Zoom", base + "#desktop-zoom=0.625"},
		{"Zoom Out", base + "#desktop-zoom=0.5625"},
	} {
		if tc.click != "" {
			app.click(tc.click)
		}
		if got := target(); got != tc.want {
			t.Errorf("after %q: %s, want %s", tc.click, got, tc.want)
		}
	}

	restarted := startZoomApp(t, path)
	if restarted.startZoom != 90 || restarted.pageZoom(restarted.currentZoom()) != 1 {
		t.Errorf("after a restart: web view at %d%%, page at %v, want 90%% and 1", restarted.startZoom, restarted.pageZoom(restarted.currentZoom()))
	}
}

func TestPageListensForTheZoomDesktopSends(t *testing.T) {
	if got, want := zoomScript(1.2), "window.dispatchEvent(new CustomEvent('radar:desktop-zoom',{detail:1.2}))"; got != want {
		t.Errorf("zoomScript(1.2) = %s, want %s", got, want)
	}
	page, err := os.ReadFile("../../web/src/utils/desktop-zoom.ts")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"'radar:desktop-zoom'", "#desktop-zoom="} {
		if !strings.Contains(string(page), name) {
			t.Errorf("the page doesn't use %s", name)
		}
	}
}
