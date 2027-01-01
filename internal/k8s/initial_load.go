package k8s

import (
	"context"
	"fmt"
	"os"
	"time"

	utilversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/dynamic"
	clientfeatures "k8s.io/client-go/features"
	"k8s.io/client-go/kubernetes"
)

const (
	defaultListPageSize int64 = 2000

	initialLoadVersionWait = 5 * time.Second
)

var (
	// API servers of every version compress LIST responses, but the streamed
	// first load only from 1.37 (WatchListCompression).
	compressedStreamsSince = utilversion.MustParseGeneric("1.37")
	// From 1.34 an API server serves every page from memory
	// (ListFromCacheSnapshot). Earlier ones read pages from etcd.
	pagesFromMemorySince = utilversion.MustParseGeneric("1.34")
)

// initialLoad is how a connection's informers fetch their first copy of the
// cluster. Updates after it always arrive over watches.
type initialLoad struct {
	// lists uses LIST requests even where the API server can stream.
	lists bool
	// pageSize pages the LISTs of Pods and ReplicaSets; 0 is one LIST each.
	pageSize int64
}

// initialLoad picks lists over streams where Radar reads the cluster from
// outside and the API server would stream uncompressed: over that network the
// extra bytes are most of the startup time. In the cluster a stream is as fast
// and costs the API server less memory. When the version can't be read, the
// load streams.
func (c *Connection) initialLoad(ctx context.Context) initialLoad {
	if !clientfeatures.FeatureGates().Enabled(clientfeatures.WatchListClient) {
		return initialLoad{lists: true, pageSize: ListPageSize}
	}
	if !initialLoadFollowsVersion() {
		return initialLoad{pageSize: ListPageSize}
	}
	ctx, cancel := context.WithTimeout(ctx, initialLoadVersionWait)
	defer cancel()
	return initialLoadFor(effectiveAPIVersionWithin(ctx, c), ListPageSize)
}

// initialLoadFollowsVersion is false in the cluster and where the operator set
// client-go's streaming switch, which then decides alone.
func initialLoadFollowsVersion() bool {
	_, set := os.LookupEnv("KUBE_FEATURE_" + string(clientfeatures.WatchListClient))
	return !set && !IsInCluster()
}

func initialLoadFor(serverVersion string, pageSize int64) initialLoad {
	version, err := utilversion.ParseGeneric(serverVersion)
	if err != nil || version.AtLeast(compressedStreamsSince) {
		return initialLoad{pageSize: pageSize}
	}
	if pageSize == 0 && version.AtLeast(pagesFromMemorySince) {
		pageSize = defaultListPageSize
	}
	return initialLoad{lists: true, pageSize: pageSize}
}

func (l initialLoad) String() string {
	switch {
	case !l.lists:
		return "streams, or lists if the API server can't stream"
	case l.pageSize > 0:
		return fmt.Sprintf("lists, with Pods and ReplicaSets in pages of %d", l.pageSize)
	default:
		return "lists"
	}
}

func (l initialLoad) typedClient(client kubernetes.Interface) kubernetes.Interface {
	if !l.lists {
		return client
	}
	return listingClient{client}
}

func (l initialLoad) dynamicClient(client dynamic.Interface) dynamic.Interface {
	if !l.lists {
		return client
	}
	return listingDynamicClient{client}
}

// client-go's reflectors look for this method on the client, and LIST instead
// of streaming when it returns true.
type listingClient struct{ kubernetes.Interface }

func (listingClient) IsWatchListSemanticsUnSupported() bool { return true }

type listingDynamicClient struct{ dynamic.Interface }

func (listingDynamicClient) IsWatchListSemanticsUnSupported() bool { return true }
