//go:build linux && (dev || production)

package main

/*
#cgo pkg-config: gtk+-3.0
#include <gtk/gtk.h>

static void setZoomLevel(gpointer widget, gpointer factor) {
	if (g_object_class_find_property(G_OBJECT_GET_CLASS(widget), "zoom-level")) {
		g_object_set(widget, "zoom-level", *(double *)factor, NULL);
	} else if (GTK_IS_CONTAINER(widget)) {
		gtk_container_foreach(GTK_CONTAINER(widget), (GtkCallback)setZoomLevel, factor);
	}
}

static gboolean setZoomLevels(gpointer factor) {
	GList *windows = gtk_window_list_toplevels();
	g_list_foreach(windows, setZoomLevel, factor);
	g_list_free(windows);
	return G_SOURCE_REMOVE;
}

static void queueZoomLevel(double factor) {
	double *copy = g_new(double, 1);
	*copy = factor;
	g_idle_add_full(G_PRIORITY_DEFAULT, setZoomLevels, copy, g_free);
}
*/
import "C"

// setWebViewZoom uses WebKitGTK's own zoom, which lasts across pages.
func (a *DesktopApp) setWebViewZoom(percent int) {
	C.queueZoomLevel(C.double(float64(percent) / 100))
}
