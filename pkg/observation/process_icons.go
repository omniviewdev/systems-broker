package observation

import (
	"context"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	// Match the viewer's admission order. On pressure, retire unreferenced art
	// first so an active row does not lose artwork to unrelated process churn.
	iconDeliveryLimit = 128
	iconReadTimeout   = 150 * time.Millisecond
)

type iconAsset struct {
	Key string `json:"key"`
	PNG []byte `json:"png"`
}

type processIconReader interface {
	ProcessIcons(context.Context, []string) ([]*v1.ProcessIcon, error)
}

// iconDelivery belongs to one observation stream and never accepts keys from
// the viewer. Only rows in the observed cut can lead to a cache read at source.
type iconDelivery struct {
	delivered map[string]struct{}
	order     [iconDeliveryLimit]string
	cursor    int
}

func (d *iconDelivery) fetch(ctx context.Context, source processIconReader, rows []row) []iconAsset {
	var keys []string
	cursor := min(d.cursor, len(rows))
	for range rows {
		if cursor == len(rows) {
			cursor = 0
		}
		key := rows[cursor].IconKey
		cursor++
		if key == "" {
			continue
		}
		if _, sent := d.delivered[key]; sent || slices.Contains(keys, key) {
			continue
		}
		if keys == nil {
			keys = make([]string, 0, client.MaxProcessIconKeys)
		}
		keys = append(keys, key)
		if len(keys) == client.MaxProcessIconKeys {
			// Missing/evicted keys near the start cannot starve later rows.
			d.cursor = cursor
			break
		}
	}
	if len(keys) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, iconReadTimeout)
	defer cancel()
	icons, err := source.ProcessIcons(ctx, keys)
	if err != nil || len(icons) == 0 {
		return nil // Artwork is optional; do not drop the process sample.
	}
	result := make([]iconAsset, len(icons))
	for i, icon := range icons {
		result[i] = iconAsset{Key: icon.GetKey(), PNG: icon.GetPng()}
	}
	return result
}

func (d *iconDelivery) sent(icons []iconAsset, rows []row) {
	var active map[string]struct{}
	for _, icon := range icons {
		if _, known := d.delivered[icon.Key]; known {
			continue
		}
		if d.delivered == nil {
			d.delivered = make(map[string]struct{}, iconDeliveryLimit)
		}
		if len(d.delivered) == iconDeliveryLimit {
			if active == nil {
				active = make(map[string]struct{}, iconDeliveryLimit)
				for _, row := range rows {
					if row.IconKey != "" {
						active[row.IconKey] = struct{}{}
					}
				}
			}
			evict := slices.IndexFunc(d.order[:], func(key string) bool {
				_, referenced := active[key]
				return !referenced
			})
			evict = max(evict, 0)
			delete(d.delivered, d.order[evict])
			copy(d.order[evict:], d.order[evict+1:])
		}
		d.order[len(d.delivered)] = icon.Key
		d.delivered[icon.Key] = struct{}{}
	}
}
