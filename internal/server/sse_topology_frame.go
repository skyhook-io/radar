package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"slices"

	"github.com/skyhook-io/radar/pkg/topology"
)

// The layout uses the builder's order, but informer iteration can reorder an
// unchanged graph. Hash sorted spans of the encoded arrays, keeping the wire
// bytes intact and including every other field verbatim.
func topologyFrame(t *topology.Topology) (json.RawMessage, [sha256.Size]byte, error) {
	data, err := t.MarshalJSON()
	if err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	h := sha256.New()
	dec := jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowDuplicateNames(true))
	if _, err := dec.ReadToken(); err != nil {
		return nil, [sha256.Size]byte{}, err
	}
	var start int64
	items := make([][]byte, 0, max(len(t.Nodes), len(t.Edges)))
	for dec.PeekKind() != '}' {
		key, err := dec.ReadToken()
		if err != nil {
			return nil, [sha256.Size]byte{}, err
		}
		switch key.String() {
		case "nodes", "edges":
			if _, err := dec.ReadToken(); err != nil {
				return nil, [sha256.Size]byte{}, err
			}
			h.Write(data[start:dec.InputOffset()])
			items = items[:0]
			for dec.PeekKind() != ']' {
				v, err := dec.ReadValue()
				if err != nil {
					return nil, [sha256.Size]byte{}, err
				}
				end := dec.InputOffset()
				items = append(items, data[end-int64(len(v)):end])
			}
			slices.SortFunc(items, bytes.Compare)
			for _, item := range items {
				h.Write(item)
			}
			start = dec.InputOffset()
			if _, err := dec.ReadToken(); err != nil {
				return nil, [sha256.Size]byte{}, err
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return nil, [sha256.Size]byte{}, err
			}
		}
	}
	h.Write(data[start:])
	var fingerprint [sha256.Size]byte
	h.Sum(fingerprint[:0])
	return data, fingerprint, nil
}
