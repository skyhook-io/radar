package k8s

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sync"
	"time"
	"unsafe"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// With Secret collection off Radar holds no Secrets, so the Secrets list and
// a Secret's page are read from the API server for each request, as the
// person asking. These reads use only that person's client: impersonating
// them, or their own token in user-token mode. Nothing they return is kept.

const (
	// LiveSecretListDefaultMax is the item budget of a live Secret list when
	// the caller has none of its own: the REST list default.
	LiveSecretListDefaultMax = 25000
	liveSecretPageSize       = 250
	// liveSecretConcurrency bounds the namespaces listed at once.
	liveSecretConcurrency = 4
)

var (
	// liveSecretByteBudget caps the memory one live list holds: the rows it
	// keeps, by retainedSecretBytes, plus every page in flight at its most.
	// An item budget alone doesn't bound it: one Secret can be over 1MiB.
	liveSecretByteBudget = 128 << 20
	// liveSecretPageBodyBytes caps one page's response body. A page over it
	// is abandoned before it is decoded and asked for again, half as long.
	// It fits a Secret at the API server's limits: 1MiB of data,
	// base64-encoded, plus 256KiB of annotations.
	liveSecretPageBodyBytes = 2 << 20
	// liveSecretReadTimeout bounds each live read, list or get.
	liveSecretReadTimeout = 30 * time.Second
)

// liveSecretPageCost is what a page in flight may hold at its most: its
// body, and the objects decoded from it.
func liveSecretPageCost() int {
	return liveSecretPageBodyBytes * (1 + liveSecretDecodeFactor())
}

// liveSecretDecodeFactor is the most retainedSecretBytes charges per byte of
// JSON body, plus the page's own copy of each Secret. The worst case is a
// Secret of minimal metadata whose labels, annotations and data each hold n
// shortest-possible keys with empty values; it searches n up to what a body
// of eight times the page allowance could hold.
var liveSecretDecodeFactor = sync.OnceValue(func() int {
	base := corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "a", UID: "00000000-0000-0000-0000-000000000000", ResourceVersion: "1", CreationTimestamp: metav1.Now()},
		Type:       corev1.SecretTypeOpaque,
	}
	encoded, err := json.Marshal(base)
	if err != nil {
		panic(err)
	}
	baseBody := len(encoded)
	baseCost := retainedSecretBytes(&base) + allocBytes(int(unsafe.Sizeof(base)))
	labelSlot, dataSlot := mapSlotBytes[string](), mapSlotBytes[[]byte]()
	worst, keyBytes := 0.0, 0
	for n := 1; n <= 8*liveSecretPageBodyBytes/7; n++ {
		keyBytes += secretKeyLength(n - 1)
		// Each entry is "key":"" and a comma; each map adds its name and braces.
		body := baseBody + 3*(n*5+keyBytes+12)
		keys := n * allocBytes(1)
		cost := baseCost + 2*(mapBytes(n, labelSlot)+keys) + mapBytes(n, dataSlot) + keys
		worst = max(worst, float64(cost)/float64(body))
	}
	return int(math.Ceil(worst))
})

// secretKeyLength is the length of the i-th shortest valid Secret key:
// letters, digits, '-', '_' and '.' give 65 keys of one character, then
// 65*65 of two, and so on.
func secretKeyLength(i int) int {
	length, count := 1, 65
	for i >= count {
		i -= count
		length++
		count *= 65
	}
	return length
}

// LiveSecretReadAvailable reports whether a Secret read for user goes live to
// the API server as them: Secret collection is off and user is a signed-in
// person. No user means Radar's own ServiceAccount, and a background identity
// (radar:system, the AI reader) runs on Radar's credentials, so neither ever
// reads live.
func LiveSecretReadAvailable(user *pkgauth.User) bool {
	return ForceDisableSecretCollection && user != nil && user.Username != "" && !user.System && !pkgauth.IsBackgroundUsername(user.Username)
}

// errLiveSecretCeilingUnchecked is a namespace whose ceiling check failed, so
// Radar didn't list it.
var errLiveSecretCeilingUnchecked = errors.New("Radar couldn't check whether its ceiling allows listing Secrets here")

// ErrLiveSecretListTooLarge is a live Secret list over its item or byte budget.
var ErrLiveSecretListTooLarge = fmt.Errorf("%w: too many Secrets to read live", k8score.ErrResourceListTooLarge)

// ErrLiveSecretUserTokenRequired is a live Secret read in user-token mode by
// a person whose request carries no token. Its text is
// UserTokenRequiredMessage, so IsUserTokenRequired recognizes it.
var ErrLiveSecretUserTokenRequired = errors.New(UserTokenRequiredMessage)

// LiveSecretList is a live list of Secrets in some namespaces. Failed holds
// the namespaces whose list failed, by code; they contribute no rows, so a
// namespace is either read in full or a gap.
type LiveSecretList struct {
	Items []*corev1.Secret
	// Read is the namespaces read in full; nil for a cluster-wide list.
	Read   []string
	Failed map[readreason.Code][]string
	// FirstErr is one failure per code, for its explanation.
	FirstErr map[readreason.Code]error
}

// LiveSecretErrorCode classifies a failed live Secret read. The request ran
// as the person, so a refusal is theirs, unless Radar's ceiling made it.
func LiveSecretErrorCode(err error) readreason.Code {
	if code, _, _ := RadarRefusal(err); code == ErrorCodeRadarCeiling {
		return readreason.RadarCeiling
	}
	switch {
	case apierrors.IsForbidden(err), apierrors.IsUnauthorized(err):
		return readreason.UserForbidden
	case apierrors.IsNotFound(err):
		return readreason.ObjectNotFound
	case errors.Is(err, k8score.ErrResourceListTooLarge):
		return readreason.ListTooLarge
	default:
		return readreason.ReadError
	}
}

// personSecretClient is the client a live Secret read for the person on ctx
// uses. It never falls back to Radar's own client.
func personSecretClient(ctx context.Context) (kubernetes.Interface, error) {
	user := pkgauth.UserFromContext(ctx)
	if !LiveSecretReadAvailable(user) {
		return nil, ErrSecretCollectionDisabled
	}
	if pkgauth.UserTokenMode() && user.Token == "" {
		// UserRESTConfig would refuse every request; say so without sending one.
		return nil, ErrLiveSecretUserTokenRequired
	}
	conn := BoundOrCurrent(ctx)
	if conn.Config() == nil {
		return nil, fmt.Errorf("cluster client not available")
	}
	cfg := UserRESTConfig(conn.Config(), user)
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return cappedPageTransport{next: rt} })
	return kubernetes.NewForConfig(cfg)
}

// errLiveSecretPageTooLarge is a page whose response body went over
// liveSecretPageBodyBytes. client-go wraps it when reading the body fails.
var errLiveSecretPageTooLarge = errors.New("the Secret page is larger than Radar reads at once")

type pageBodyKey struct{}

// pageBody is a page request's body allowance and what it has read.
type pageBody struct {
	limit int64
	read  int64
}

// cappedPageTransport stops reading a page's response body at its allowance,
// so a page too large to hold is never read in full or decoded.
type cappedPageTransport struct{ next http.RoundTripper }

func (t cappedPageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	page, ok := req.Context().Value(pageBodyKey{}).(*pageBody)
	if err != nil || !ok || resp.Body == nil {
		return resp, err
	}
	if resp.ContentLength > page.limit {
		resp.Body.Close()
		return nil, errLiveSecretPageTooLarge
	}
	resp.Body = &cappedBody{ReadCloser: resp.Body, page: page}
	return resp, nil
}

type cappedBody struct {
	io.ReadCloser
	page *pageBody
}

func (b *cappedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.page.read += int64(n)
	if b.page.read > b.page.limit {
		return n, errLiveSecretPageTooLarge
	}
	return n, err
}

// StripLiveSecret gives a Secret read from the API server the shape the cache
// serves: no managed fields and no kubectl last-applied annotation.
func StripLiveSecret(secret *corev1.Secret) *corev1.Secret {
	secret.ManagedFields = nil
	delete(secret.Annotations, "kubectl.kubernetes.io/last-applied-configuration")
	return secret
}

// GetSecretLive reads one Secret as the person on ctx.
func GetSecretLive(ctx context.Context, namespace, name string) (*corev1.Secret, error) {
	client, err := personSecretClient(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, liveSecretReadTimeout)
	defer cancel()
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	secret.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
	return StripLiveSecret(secret), nil
}

// ListSecretsLive lists Secrets as the person on ctx: across the cluster when
// namespaces is nil, otherwise in each namespace. The caller has already
// authorized exactly these namespaces. Every continuation token is followed,
// so a namespace's rows are complete or the namespace is a failure. Rows are
// served as a list serves them: Helm release Secrets without values.
//
// It fails with ErrLiveSecretListTooLarge when the rows exceed maxItems or the
// byte budget, and with the cause when a cluster-wide list fails or ctx ends.
// A per-namespace failure is reported in Failed instead.
func ListSecretsLive(ctx context.Context, namespaces []string, maxItems int) (LiveSecretList, error) {
	return ListSecretsLiveWithSelector(ctx, namespaces, maxItems, "")
}

// ListSecretsLiveWithSelector is ListSecretsLive with an optional Kubernetes
// labelSelector passed to the API server so non-matching Secrets do not consume
// the item or byte budget.
func ListSecretsLiveWithSelector(ctx context.Context, namespaces []string, maxItems int, labelSelector string) (LiveSecretList, error) {
	if maxItems < 1 {
		return LiveSecretList{}, fmt.Errorf("maxItems must be positive")
	}
	client, err := personSecretClient(ctx)
	if err != nil {
		return LiveSecretList{}, err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, liveSecretReadTimeout)
	defer cancel()
	budget := &liveSecretBudget{items: maxItems, bytes: liveSecretByteBudget, cancel: cancel, settled: make(chan struct{})}

	var refused, unchecked []string
	if namespaces == nil && pkgauth.ConstrainedImpersonation() {
		// The ceiling grants Secrets per namespace, so a cluster-wide list as
		// the person is refused even for a cluster admin. List where the
		// ceiling allows and report the rest without sending them.
		all := slices.Sorted(slices.Values(BoundOrCurrent(ctx).AllNamespaceNames()))
		namespaces, refused, unchecked = PartitionNamespacesByCeiling(ctx, "", "secrets", "list", all)
	}

	if namespaces == nil {
		items, err := listSecretNamespace(ctx, client, metav1.NamespaceAll, budget, labelSelector)
		if budget.exceeded() {
			return LiveSecretList{}, ErrLiveSecretListTooLarge
		}
		if err != nil {
			return LiveSecretList{}, err
		}
		sortSecrets(items)
		return LiveSecretList{Items: items}, nil
	}

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		result = LiveSecretList{Read: []string{}, Failed: map[readreason.Code][]string{}, FirstErr: map[readreason.Code]error{}}
		slots  = make(chan struct{}, liveSecretConcurrency)
	)
	for _, ns := range refused {
		result.fail(ns, CeilingRefusalError(authv1.ResourceAttributes{Namespace: ns, Resource: "secrets", Verb: "list"}))
	}
	for _, ns := range unchecked {
		result.fail(ns, errLiveSecretCeilingUnchecked)
	}
	for _, ns := range namespaces {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				mu.Lock()
				result.fail(ns, ctx.Err())
				mu.Unlock()
				return
			}
			items, err := listSecretNamespace(ctx, client, ns, budget, labelSelector)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				result.fail(ns, err)
				return
			}
			result.Items = append(result.Items, items...)
			result.Read = append(result.Read, ns)
		}()
	}
	wg.Wait()
	if budget.exceeded() {
		return LiveSecretList{}, ErrLiveSecretListTooLarge
	}
	if err := parent.Err(); err != nil {
		// The caller went away: nobody reads the answer.
		return LiveSecretList{}, err
	}
	slices.Sort(result.Read)
	for code := range result.Failed {
		slices.Sort(result.Failed[code])
	}
	sortSecrets(result.Items)
	return result, nil
}

func (l *LiveSecretList) fail(namespace string, err error) {
	code := LiveSecretErrorCode(err)
	l.Failed[code] = append(l.Failed[code], namespace)
	if _, ok := l.FirstErr[code]; !ok {
		l.FirstErr[code] = err
	}
}

// listSecretNamespace lists every page of one namespace (or all of them).
// A page whose body is over its allowance is asked for again with half the
// limit; later pages grow back while they come in well under it.
func listSecretNamespace(ctx context.Context, client kubernetes.Interface, namespace string, budget *liveSecretBudget, labelSelector string) ([]*corev1.Secret, error) {
	var items []*corev1.Secret
	options := metav1.ListOptions{LabelSelector: labelSelector}
	pageSize := liveSecretPageSize
	for {
		remaining, err := budget.reserve(ctx)
		if err != nil {
			return nil, err
		}
		// One more than the item budget allows proves the list is over it.
		options.Limit = int64(min(pageSize, remaining+1))
		body := &pageBody{limit: int64(liveSecretPageBodyBytes)}
		page, err := client.CoreV1().Secrets(namespace).List(context.WithValue(ctx, pageBodyKey{}, body), options)
		if errors.Is(err, errLiveSecretPageTooLarge) {
			budget.settle(0, 0)
			if options.Limit == 1 {
				// One Secret is over the allowance of a whole page.
				budget.exceed()
				return nil, ErrLiveSecretListTooLarge
			}
			pageSize = int(options.Limit) / 2
			continue
		}
		if err != nil {
			budget.settle(0, 0)
			return nil, err
		}
		rows, size := keepSecretRows(page)
		if !budget.settle(len(rows), size) {
			return nil, ErrLiveSecretListTooLarge
		}
		items = append(items, rows...)
		if page.Continue == "" {
			return items, nil
		}
		options.Continue = page.Continue
		if body.read < body.limit/4 {
			pageSize = min(pageSize*2, liveSecretPageSize)
		}
	}
}

// keepSecretRows projects a page's Secrets into rows of their own and
// empties the page, so a kept row holds nothing of it alive: not its backing
// array, and not the Helm release payloads the rows leave out. size is what
// the rows hold, by retainedSecretBytes.
func keepSecretRows(page *corev1.SecretList) (rows []*corev1.Secret, size int) {
	rows = make([]*corev1.Secret, 0, len(page.Items))
	for i := range page.Items {
		row := new(corev1.Secret)
		*row = *k8score.WithoutHelmReleaseValues(StripLiveSecret(&page.Items[i]))
		page.Items[i] = corev1.Secret{}
		size += retainedSecretBytes(row)
		rows = append(rows, row)
	}
	page.Items = nil
	return rows, size
}

// retainedSecretBytes estimates, from above, the heap a decoded Secret holds:
// every allocation at its allocator size class or above, and every map at the
// most slots Go's maps give its entries. Protobuf size doesn't bound it: a
// map of many short keys costs several times its encoding.
func retainedSecretBytes(secret *corev1.Secret) int {
	n := allocBytes(int(unsafe.Sizeof(*secret)))
	for _, v := range []string{secret.Name, secret.GenerateName, secret.Namespace, secret.SelfLink, string(secret.UID), secret.ResourceVersion, string(secret.Type)} {
		n += allocBytes(len(v))
	}
	for _, m := range []map[string]string{secret.Labels, secret.Annotations, secret.StringData} {
		if m != nil {
			n += mapBytes(len(m), mapSlotBytes[string]())
		}
		for k, v := range m {
			n += allocBytes(len(k)) + allocBytes(len(v))
		}
	}
	if secret.Data != nil {
		n += mapBytes(len(secret.Data), mapSlotBytes[[]byte]())
	}
	for k, v := range secret.Data {
		n += allocBytes(len(k)) + allocBytes(len(v))
	}
	// A decoded slice can have up to twice its length in capacity.
	n += allocBytes(2 * len(secret.Finalizers) * int(unsafe.Sizeof("")))
	for _, f := range secret.Finalizers {
		n += allocBytes(len(f))
	}
	n += allocBytes(2 * len(secret.OwnerReferences) * int(unsafe.Sizeof(metav1.OwnerReference{})))
	for _, o := range secret.OwnerReferences {
		n += allocBytes(len(o.APIVersion)) + allocBytes(len(o.Kind)) + allocBytes(len(o.Name)) + allocBytes(len(o.UID)) + 2*allocBytes(1)
	}
	if secret.DeletionTimestamp != nil {
		n += allocBytes(int(unsafe.Sizeof(*secret.DeletionTimestamp)))
	}
	if secret.DeletionGracePeriodSeconds != nil {
		n += allocBytes(8)
	}
	if secret.Immutable != nil {
		n += allocBytes(1)
	}
	return n
}

// Go's maps hold entries in tables of at most 1024 slots, filled to 7/8
// before they grow. A full table splits into two, each 7/16 full.
const (
	mapTableSlots   = 1024
	mapHeaderBytes  = 64
	mapTableHeader  = 64
	mapMinTableFill = mapTableSlots * 7 / 16
)

// mapSlotBytes is one slot of a map[string]V: its key, its value and its
// control byte.
func mapSlotBytes[V any]() int {
	var v V
	return int(unsafe.Sizeof("")) + int(unsafe.Sizeof(v)) + 1
}

// mapBytes is the most heap a map of n entries holds, before its keys' and
// values' own bytes.
func mapBytes(n, slotBytes int) int {
	if n <= mapTableSlots*7/8 {
		slots := max(8, nextPowerOfTwo((n*8+6)/7))
		return mapHeaderBytes + mapTableHeader + allocBytes(slots*slotBytes)
	}
	tables := (n + mapMinTableFill - 1) / mapMinTableFill
	return mapHeaderBytes + allocBytes(nextPowerOfTwo(tables)*8) + tables*(mapTableHeader+allocBytes(mapTableSlots*slotBytes))
}

// allocBytes is at or above the heap an allocation of n bytes takes: Go's
// size classes up to 32KiB are never above the next power of two, and larger
// objects take whole 8KiB pages.
func allocBytes(n int) int {
	switch {
	case n <= 0:
		return 0
	case n <= 8:
		return 8
	case n <= 32<<10:
		return nextPowerOfTwo(n)
	default:
		return (n + 8<<10 - 1) &^ (8<<10 - 1)
	}
}

func nextPowerOfTwo(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}

// liveSecretBudget is one list's item and byte budget, shared by the
// namespaces it reads at once. Before asking for a page a reader reserves the
// most a page can cost (liveSecretPageCost), so the rows kept and the pages
// in flight together stay within the byte budget. Going over it ends every
// read.
type liveSecretBudget struct {
	mu       sync.Mutex
	items    int
	bytes    int
	inFlight int
	over     bool
	cancel   context.CancelFunc
	// settled is closed, and replaced, whenever a reservation is returned.
	settled chan struct{}
}

// reserve waits until the budget can pay for a page in flight and returns
// the items left in the budget.
func (b *liveSecretBudget) reserve(ctx context.Context) (int, error) {
	cost := liveSecretPageCost()
	for {
		b.mu.Lock()
		if b.over {
			b.mu.Unlock()
			return 0, ErrLiveSecretListTooLarge
		}
		if b.bytes >= cost {
			b.bytes -= cost
			b.inFlight++
			remaining := max(b.items, 0)
			b.mu.Unlock()
			return remaining, nil
		}
		if b.inFlight == 0 {
			// Nothing will be returned: the rows kept leave no room for
			// another page.
			b.overLocked()
			b.mu.Unlock()
			return 0, ErrLiveSecretListTooLarge
		}
		settled := b.settled
		b.mu.Unlock()
		select {
		case <-settled:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// settle returns a page's reservation, keeping what its rows hold. It
// reports false when the rows put the list over its budget.
func (b *liveSecretBudget) settle(rows, size int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inFlight--
	b.items -= rows
	b.bytes += liveSecretPageCost() - size
	close(b.settled)
	b.settled = make(chan struct{})
	if b.items < 0 || b.bytes < 0 {
		b.overLocked()
		return false
	}
	return true
}

func (b *liveSecretBudget) exceed() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.overLocked()
}

func (b *liveSecretBudget) overLocked() {
	if !b.over {
		b.over = true
		b.cancel()
	}
}

func (b *liveSecretBudget) exceeded() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.over
}

func sortSecrets(items []*corev1.Secret) {
	slices.SortFunc(items, func(a, b *corev1.Secret) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
}
