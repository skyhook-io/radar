//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	monitorDefaultToPrimary = 1
	mdtEffectiveDPI         = 0
	defaultWindowsDPI       = 96
)

type winRect struct {
	Left, Top, Right, Bottom int32
}

type winMonitorInfo struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
}

var (
	procMonitorFromWindow = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW   = user32.NewProc("GetMonitorInfoW")

	shcoreDLL            = windows.NewLazySystemDLL("shcore.dll")
	procGetDpiForMonitor = shcoreDLL.NewProc("GetDpiForMonitor")
)

// primaryScreenBounds returns the primary Windows monitor's work area (minus
// taskbar) in logical 96-DPI pixels before Wails creates the window.
func primaryScreenBounds() (width, height int, isWorkArea bool) {
	hmon, _, _ := procMonitorFromWindow.Call(0, monitorDefaultToPrimary)
	if hmon == 0 {
		return 0, 0, false
	}
	var mi winMonitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	ok, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return 0, 0, false
	}
	physW := int(mi.RcWork.Right - mi.RcWork.Left)
	physH := int(mi.RcWork.Bottom - mi.RcWork.Top)
	if physW <= 0 || physH <= 0 {
		return 0, 0, false
	}

	if procGetDpiForMonitor.Find() != nil {
		return 0, 0, false
	}
	var dpiX, dpiY uint32
	hr, _, _ := procGetDpiForMonitor.Call(hmon, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY)))
	if hr != 0 || dpiX == 0 || dpiY == 0 {
		return 0, 0, false
	}
	return physW * defaultWindowsDPI / int(dpiX), physH * defaultWindowsDPI / int(dpiY), true
}
