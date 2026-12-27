package observation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type iconReadFunc func(context.Context, []string) ([]*v1.ProcessIcon, error)

func (f iconReadFunc) ProcessIcons(ctx context.Context, keys []string) ([]*v1.ProcessIcon, error) {
	return f(ctx, keys)
}

func TestProcessIconAssetsDeduplicateAndResendAfterEviction(t *testing.T) {
	t.Parallel()
	var delivery iconDelivery
	a, b := fmt.Sprintf("%064x", 1000), fmt.Sprintf("%064x", 1001)
	rows := []row{{IconKey: a}, {IconKey: b}, {IconKey: a}}
	var requests [][]string
	read := iconReadFunc(func(_ context.Context, keys []string) ([]*v1.ProcessIcon, error) {
		requests = append(requests, slices.Clone(keys))
		icons := make([]*v1.ProcessIcon, len(keys))
		for i, key := range keys {
			icons[i] = &v1.ProcessIcon{Key: key, Png: []byte{1, 2, 3}}
		}
		return icons, nil
	})
	assets := delivery.fetch(t.Context(), read, rows)
	if len(requests) != 1 || !slices.Equal(requests[0], []string{a, b}) || len(assets) != 2 || assets[0].Key != a ||
		assets[1].Key != b {
		t.Fatal("shared row art did not produce one asset per distinct key")
	}
	wire, err := json.Marshal(assets[0])
	var fields map[string]string
	if err != nil || json.Unmarshal(wire, &fields) != nil || len(fields) != 2 ||
		fields["key"] != a || fields["png"] != "AQID" {
		t.Fatal("sidecar does not contain only the key and base64 bytes")
	}
	// Encoding may have excluded b with its last row. Only transmitted data
	// can become known to the receiver.
	delivery.sent(assets[:1], rows)
	next := delivery.fetch(t.Context(), read, rows)
	if len(next) != 1 || next[0].Key != b {
		t.Fatal("skipped icon counted as sent, or sent bytes were duplicated")
	}
	delivery.sent(next, rows)
	if warm := delivery.fetch(t.Context(), read, rows); len(warm) != 0 || len(requests) != 2 {
		t.Fatal("warm rows fetched artwork again")
	}
	for i := range 3 * iconDeliveryLimit {
		churn := fmt.Sprintf("%064x", i)
		delivery.sent([]iconAsset{{Key: churn}}, []row{{IconKey: a}, {IconKey: churn}})
		if innerAssets := delivery.fetch(t.Context(), read, rows[:1]); len(innerAssets) != 0 {
			t.Fatal("unrelated icon churn forced a live row to fetch again")
		}
	}
	resend := delivery.fetch(t.Context(), read, rows)
	if len(resend) != 1 || resend[0].Key != b {
		t.Fatal("evicted artwork did not recover on its process's return")
	}
}

func TestProcessIconRequestRotatesPastEvictedKeys(t *testing.T) {
	t.Parallel()
	var delivery iconDelivery
	rows := make([]row, 16)
	for i := range rows {
		rows[i].IconKey = fmt.Sprintf("%064x", i)
	}
	last := rows[len(rows)-1].IconKey
	reader := iconReadFunc(func(_ context.Context, keys []string) ([]*v1.ProcessIcon, error) {
		if len(keys) > 8 {
			t.Fatal("one credit exceeded the icon request bound")
		}
		if slices.Contains(keys, last) {
			return []*v1.ProcessIcon{{Key: last, Png: []byte{1}}}, nil
		}
		return nil, nil
	})
	if unavailable := delivery.fetch(t.Context(), reader, rows); len(unavailable) != 0 {
		t.Fatal("unavailable key produced an asset")
	}
	if assets := delivery.fetch(t.Context(), reader, rows); len(assets) != 1 || assets[0].Key != last {
		t.Fatal("evicted keys starved available artwork")
	}
}

func TestProcessIconReadRetriesOnLaterCredit(t *testing.T) {
	t.Parallel()
	var delivery iconDelivery
	target := fmt.Sprintf("%064x", 1)
	rows := []row{{IconKey: target}}
	tried := false
	read := iconReadFunc(func(_ context.Context, keys []string) ([]*v1.ProcessIcon, error) {
		if !tried {
			tried = true
			return nil, context.DeadlineExceeded
		}
		return []*v1.ProcessIcon{{Key: keys[0], Png: []byte{1}}}, nil
	})
	delivery.sent(delivery.fetch(t.Context(), read, rows), rows)
	if icons := delivery.fetch(t.Context(), read, rows); len(icons) != 1 || icons[0].Key != target {
		t.Fatal("a failed source read marked current artwork as delivered")
	}
}

func BenchmarkProcessIconWarmDelivery512Rows(b *testing.B) {
	var delivery iconDelivery
	rows := make([]row, 512)
	for i := range rows {
		rows[i].IconKey = fmt.Sprintf("%064x", i%16)
		delivery.sent([]iconAsset{{Key: rows[i].IconKey}}, rows)
	}
	reader := iconReadFunc(func(context.Context, []string) ([]*v1.ProcessIcon, error) {
		b.Fatal("warm cut asked the source for artwork")
		return nil, nil
	})
	b.ReportAllocs()
	for b.Loop() {
		delivery.fetch(b.Context(), reader, rows)
	}
}
