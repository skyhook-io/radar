package app

import (
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/skyhook-io/radar/internal/customrelations"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
)

// How often Radar looks for changed rule files. The files are small, so a
// re-read is cheap, and polling also catches edits made through links.
const customRelationsPollInterval = 2 * time.Second

// customRelationsDir is the folder of local relationship rule files,
// ~/.radar/relations. It is empty when the home directory is unknown.
func customRelationsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".radar", "relations")
}

// LoadCustomRelations applies the local rule files once, before the cluster
// connects, so the first caches already watch the kinds the rules read.
func LoadCustomRelations() {
	dir := customRelationsDir()
	if dir == "" {
		log.Printf("[custom-relations] no home directory; local rule files are off")
		return
	}
	customrelations.Default.LoadDir(dir)
	files := 0
	if local := customrelations.Default.Status().Local; local != nil {
		files = len(local.Files)
	}
	log.Printf("[custom-relations] reading rule files from %s (%d now)", dir, files)
}

// WatchCustomRelations keeps the local rule files applied while Radar runs
// and redraws srv's topology, and starts any watches new rules need, whenever
// the rules in effect change, from the files or from Radar Hub.
func WatchCustomRelations(srv *server.Server) {
	customrelations.Default.OnChange(func() {
		srv.RefreshTopology()
		k8s.ReconcileCustomRelationWatches(srv.RefreshTopology)
	})
	if dir := customRelationsDir(); dir != "" {
		customrelations.Default.WatchDir(dir, customRelationsPollInterval, nil)
	}
}
