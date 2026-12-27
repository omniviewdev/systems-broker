//go:build linux

package linuxzfs

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const testArcstats = `13 1 0x01 147 39984 5371292431 1027433946578452
name                            type data
hits                            4    1000
misses                          4    50
demand_data_hits                4    700
demand_data_misses              4    20
demand_metadata_hits            4    250
demand_metadata_misses          4    10
prefetch_data_hits              4    40
prefetch_data_misses            4    15
prefetch_metadata_hits          4    10
prefetch_metadata_misses        4    5
c                               4    4000000
c_min                           4    1000000
c_max                           4    8000000
size                            4    3000000
data_size                       4    2000000
metadata_size                   4    900000
mru_evictable_data              4    600000
mru_evictable_metadata          4    100000
mfu_evictable_data              4    800000
mfu_evictable_metadata          4    200000
l2_hits                         4    0
memory_throttle_count           4    0
memory_available_bytes          3    -4096
arc_no_grow                     4    1
`

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectReadsCacheAndEveryPoolState(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	kstat, module := filepath.Join(root, "kstat"), filepath.Join(root, "module")
	writeFile(t, filepath.Join(kstat, "arcstats"), testArcstats)
	writeFile(t, filepath.Join(kstat, "tank", "state"), "ONLINE\n")
	writeFile(t, filepath.Join(kstat, "tank", "guid"), "1234567890\n")
	writeFile(t, filepath.Join(kstat, "rpool", "state"), "DEGRADED\n")
	writeFile(t, filepath.Join(kstat, "new pool", "state"), "RESILVERING\n")
	writeFile(t, filepath.Join(kstat, "odd", "state"), "on line\n")
	writeFile(t, filepath.Join(kstat, "$import", "state"), "TRANSITIONING\n")
	writeFile(t, filepath.Join(kstat, "notapool", "other"), "x")
	writeFile(t, filepath.Join(module, "version"), "2.3.4-pve1\n")
	writeFile(t, filepath.Join(module, "parameters", "zfs_arc_pc_percent"), "0\n")

	batch, err := newProbe(kstat, module).Collect(t.Context(), &v1.Request{Probe: Probe})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(batch.GetRecords()))
	pools := map[string]*v1.ZfsPool{}
	var arc *v1.ZfsArc
	for _, r := range batch.GetRecords() {
		ids = append(ids, r.GetId())
		if pool := r.GetZfsPool(); pool != nil {
			pools[pool.GetName()] = pool
		}
		if r.GetZfsArc() != nil {
			arc = r.GetZfsArc()
		}
	}
	want := "zfs-arc,zfs-pool/new pool,zfs-pool/odd,zfs-pool/rpool,zfs-pool/tank/1234567890"
	if strings.Join(ids, ",") != want {
		t.Fatalf("record IDs %v, want %s", ids, want)
	}
	if arc.GetSizeBytes() != 3_000_000 || arc.GetTargetBytes() != 4_000_000 || arc.GetMinBytes() != 1_000_000 ||
		arc.GetMaxBytes() != 8_000_000 || arc.GetEvictableBytes() != 1_700_000 || arc.GetHits() != 1000 ||
		arc.GetPrefetchMetadataMisses() != 5 || arc.GetMemoryAvailableBytes() != -4096 || !arc.GetNoGrow() ||
		arc.GetModuleVersion() != "2.3.4-pve1" || arc.PageCachePercent == nil || arc.L2Hits == nil ||
		arc.L2Misses != nil {
		t.Fatalf("cache: %v", arc)
	}
	if pools["tank"].GetState() != v1.ZfsPoolState_ZFS_POOL_STATE_ONLINE ||
		pools["rpool"].GetState() != v1.ZfsPoolState_ZFS_POOL_STATE_DEGRADED {
		t.Fatalf("known states: %v", pools)
	}
	if unknown := pools["new pool"]; unknown.GetState() != v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED ||
		unknown.GetStateText() != "RESILVERING" {
		t.Fatalf("an unknown state word must keep its text: %v", unknown)
	}
	if odd := pools["odd"]; odd.GetState() != v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED || odd.GetStateText() != "" ||
		!batch.GetMetadata().GetPartial() {
		t.Fatalf("unexpected text must be dropped and reported: %v %v", odd, batch.GetMetadata())
	}
}

func TestArcstatsRepeatedOrMalformedValuesStayAbsent(t *testing.T) {
	t.Parallel()
	repeated := testArcstats + "size                            4    1\nmfu_evictable_data 4 5\n"
	arc, err := parseArcstats(bufio.NewScanner(strings.NewReader(repeated)))
	if err != nil {
		t.Fatal(err)
	}
	if arc.SizeBytes != nil || arc.EvictableBytes != nil || arc.GetTargetBytes() != 4_000_000 {
		t.Fatalf("a repeated name must leave only that value absent: %v", arc)
	}
	odd := strings.Replace(testArcstats, "hits                            4    1000", "hits 4 x", 1)
	arc, err = parseArcstats(bufio.NewScanner(strings.NewReader(odd)))
	if err != nil || arc.Hits != nil || arc.GetMisses() != 50 {
		t.Fatalf("a malformed value must stay absent: %v %v", arc, err)
	}
	if _, err = parseArcstats(bufio.NewScanner(strings.NewReader(testArcstats + "broken line\n"))); err == nil {
		t.Fatal("a line without three fields must fail the read")
	}
}

func TestCollectWithoutModuleIsNotFound(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "absent")
	p := newProbe(missing, missing)
	_, err := p.Collect(t.Context(), &v1.Request{Probe: Probe})
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_NOT_FOUND {
		t.Fatalf("missing kstat directory: %v", err)
	}
	if c := p.Capability(t.Context()); c.GetStatus() != v1.CapabilityStatus_CAP_API_MISSING {
		t.Fatalf("capability: %v", c)
	}
}
