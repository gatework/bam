package dns

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gatework/bam"
)

// Bound both pending branches and the visited set across all child collections.
// Each individual collection has the transport's independent HAL page limit.
const maxZoneCandidates = 1024

// LookupZone finds an ordinary zone by absolute name within one view, including
// subzones and zones with multi-label names. Names are compared without case or
// a final root dot. Missing and duplicate matches return bam.ErrNotFound and
// bam.ErrAmbiguous respectively. At most 1,024 matching zones are considered.
func (c *Client) LookupZone(ctx context.Context, viewID int64, name string) (Zone, error) {
	return c.lookupZone(ctx, viewID, name, false)
}

// ContainingZone finds the most specific ordinary zone containing name in the
// given view, including an exact zone apex. It compares whole labels without
// case or a final root dot. Equally specific matches return bam.ErrAmbiguous.
// A damaged hierarchy or more than 1,024 matching zones returns a protocol
// error. Incomplete traversal never returns a less specific fallback.
func (c *Client) ContainingZone(ctx context.Context, viewID int64, name string) (Zone, error) {
	return c.lookupZone(ctx, viewID, name, true)
}

type zoneBranch struct {
	zones Zones
	name  zoneName
}

func (c *Client) lookupZone(ctx context.Context, viewID int64, name string, includeAncestors bool) (Zone, error) {
	if viewID <= 0 {
		return Zone{}, fmt.Errorf("dns: view id must be positive")
	}
	target, err := parseZoneName(name)
	if err != nil {
		return Zone{}, err
	}
	ctx = c.client.BindSession(ctx)
	pending := []zoneBranch{{zones: c.Zones(viewID)}}
	visited := make(map[int64]struct{})
	var best zoneMatch
	for len(pending) > 0 {
		branch := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for zone, err := range branch.zones.All(ctx, bam.ListOptions{}) {
			if err != nil {
				return Zone{}, err
			}
			absolute, err := branch.check(zone, viewID)
			if err != nil {
				return Zone{}, err
			}
			exact := absolute == target
			if !exact && !target.isBelow(absolute) {
				continue
			}
			if _, seen := visited[zone.ID]; seen {
				return Zone{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "zone hierarchy repeats a resource"}
			}
			if len(visited) >= maxZoneCandidates {
				return Zone{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "zone hierarchy search limit reached"}
			}
			visited[zone.ID] = struct{}{}
			if !exact {
				pending = append(pending, zoneBranch{zones: c.Subzones(zone.ID), name: absolute})
			}
			best.consider(zone, absolute)
			if exact && best.ambiguous {
				return Zone{}, bam.ErrAmbiguous
			}
		}
	}
	return best.result(target, includeAncestors)
}

func (b zoneBranch) check(zone Zone, viewID int64) (zoneName, error) {
	absolute, err := parseZoneName(zone.AbsoluteName)
	if err != nil || zone.ID <= 0 || zone.Type != "Zone" || zone.View.ID != viewID {
		return zoneName{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "zone lookup requires a complete ordinary zone in the selected view", Err: err}
	}
	if b.name.value != "" && !absolute.isBelow(b.name) {
		return zoneName{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "subzone does not descend from its parent"}
	}
	return absolute, nil
}

type zoneMatch struct {
	zone      Zone
	name      zoneName
	ambiguous bool
}

func (m *zoneMatch) consider(zone Zone, name zoneName) {
	// All candidates are normalized whole-label suffixes of the same name.
	// A longer suffix is always more specific, even for multi-label children.
	if len(name.value) > len(m.name.value) {
		*m = zoneMatch{zone: zone, name: name}
	} else if name == m.name {
		m.ambiguous = true
	}
}

func (m *zoneMatch) result(target zoneName, includeAncestors bool) (Zone, error) {
	if m.name.value == "" || !includeAncestors && m.name != target {
		return Zone{}, bam.ErrNotFound
	}
	if m.ambiguous {
		return Zone{}, bam.ErrAmbiguous
	}
	return m.zone, nil
}
