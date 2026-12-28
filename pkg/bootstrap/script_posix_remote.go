package bootstrap

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const posixDiscovery = `set -eu
system=$(uname -s)
machine=$(uname -m)
case "$system" in Linux) platform=linux ;; Darwin) platform=darwin ;; *) exit 65 ;; esac
case "$machine" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) exit 66 ;; esac
printf 'SB_DISCOVERY_V1\n%s\n%s\n' "$platform" "$arch"
uname -r
`

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func posixCommand(script string) []string { return []string{"sh", "-c", script} }

func cacheSlot(digest string, count int) (int, error) {
	const digestWordHexBytes = 8
	if len(digest) != hex.EncodedLen(sha256.Size) || count < 1 || count > maxCacheEntries {
		return 0, errors.New("bootstrap: invalid cache digest or slot count")
	}
	value, err := strconv.ParseUint(digest[:digestWordHexBytes], 16, 32)
	if err != nil {
		return 0, fmt.Errorf("bootstrap: cache digest: %w", err)
	}
	slot := value % uint64(count)
	if slot >= maxCacheEntries {
		return 0, errors.New("bootstrap: cache slot outside bounds")
	}
	return int(slot), nil
}

func posixLifecycle(o *normalizedOptions, artifact *Artifact, token string) (string, error) {
	slot, err := cacheSlot(artifact.SHA256, o.Cache.MaxEntries)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	assign := func(key, value string) { b.WriteString(key + "=" + shellQuote(value) + "\n") }
	assign("owner", o.OwnerID)
	assign("token", token)
	assign("digest", artifact.SHA256)
	assign("size", strconv.FormatInt(artifact.Size, 10))
	var uploadSeconds int64
	if artifact.Platform == platformLinux {
		uploadSeconds = int64((o.BootstrapTimeout + time.Second - 1) / time.Second)
	}
	assign("upload_timeout", strconv.FormatInt(uploadSeconds, 10))
	assign("max_lifetime", o.MaxSessionDuration.String())
	assign("stale_limit", strconv.Itoa(o.StaleLimit))
	assign("cache_enabled", strconv.FormatBool(o.Cache.Enabled))
	assign("cache_requested", o.Cache.Directory)
	assign("cache_marker", "SB_CACHE_V1 "+strconv.FormatInt(o.Cache.MaxBytes, 10)+" "+strconv.Itoa(o.Cache.MaxEntries))
	assign("cache_slot", strconv.Itoa(slot))
	assign("filesystem_policy", o.FilesystemPolicy)
	assign("service_policy", o.ServicePolicy)
	assign("package_policy", o.PackagePolicy)
	assign("collection_grants", o.CollectionGrants)
	assign("process_control", strconv.FormatBool(o.ProcessControl))
	assign("device_details", strconv.FormatBool(o.DeviceDetails))
	assign("drive_topology", strconv.FormatBool(o.DriveTopology))
	assign("enclosure_queries", strconv.FormatBool(o.EnclosureQueries))
	assign("process_detail", strconv.FormatBool(o.ProcessDetail))
	assign("process_inventory", strconv.FormatBool(o.ProcessInventory))
	assign("process_icons", strconv.FormatBool(o.ProcessIcons))
	assign("service_processes", strconv.FormatBool(o.ServiceProcesses))
	assign("logs", strconv.FormatBool(o.Logs))
	bases := `/tmp "${HOME:-}"`
	if len(o.RemoteDirs) != 0 {
		quoted := make([]string, len(o.RemoteDirs))
		for i, path := range o.RemoteDirs {
			quoted[i] = shellQuote(path)
		}
		bases = strings.Join(quoted, " ")
	}
	b.WriteString(strings.ReplaceAll(posixLifecycleBody, "@BASES@", bases))
	return b.String(), nil
}

const posixLifecycleBody = `set -eu
umask 077
session=''
child=''
artifact_path=''
die() { printf 'systems-broker bootstrap: %s\n' "$1" >&2; exit 1; }
require() {
    for utility; do
        command -v "$utility" >/dev/null 2>&1 || die "$utility is required for remote deployment"
    done
}
require find mkdir chmod mv rm wc head
head -c 1 </dev/null >/dev/null 2>&1 || die 'head -c is required for binary transfer'
if [ "$upload_timeout" -gt 0 ]; then require timeout; fi
if [ "$stale_limit" -gt 0 ]; then
    ps -p "$$" >/dev/null 2>&1 || die 'ps -p is required for stale reconciliation; configure DisableReconcile'
fi
if [ "$cache_enabled" = true ]; then require ln cat sleep; fi
if command -v sha256sum >/dev/null 2>&1; then
    hash_tool=sha256sum
elif command -v shasum >/dev/null 2>&1; then
    hash_tool=shasum
else
    die 'sha256sum or shasum is required for remote integrity verification'
fi
private_dir() {
    [ -d "$1" ] && [ ! -L "$1" ] && [ -O "$1" ] &&
    [ "$(find "$1" -prune -type d -perm 0700 2>/dev/null)" = "$1" ]
}
trusted_chain() (
    chain=$1
    while :; do
        [ -d "$chain" ] && [ ! -L "$chain" ] || return 1
        if [ ! -O "$chain" ] && [ "$(find "$chain" -prune -user 0 2>/dev/null)" != "$chain" ]; then return 1; fi
        [ "$(find "$chain" -prune -type d \( \( ! -perm -0020 ! -perm -0002 \) -o -perm -1000 \) 2>/dev/null)" = "$chain" ] || return 1
        [ "$chain" = / ] && return 0
        chain=${chain%/*}
        [ -n "$chain" ] || chain=/
    done
)
process_live() {
    kill -0 "$1" 2>/dev/null || ps -p "$1" >/dev/null 2>&1
}
valid_pid() {
    case "$1" in ''|*[!0-9]*) return 1 ;; esac
    [ "${#1}" -le 10 ] && [ "$1" -gt 1 ] 2>/dev/null
}
write_marker() {
    printf 'SB_SESSION_V1 %s %s %s %s %s\n' "$owner" "$1" "$$" "$2" "$token" > "$session/.owner.new"
    mv -f -- "$session/.owner.new" "$session/.owner"
}
own_session() {
    private_dir "$session" || return 1
    [ -f "$session/.owner" ] && [ ! -L "$session/.owner" ] || return 1
    IFS=' ' read -r mark own phase parent sub nonce extra < "$session/.owner" || return 1
    [ "$mark" = SB_SESSION_V1 ] && [ "$own" = "$owner" ] && [ "$nonce" = "$token" ] && [ -z "$extra" ]
}
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    # A status line written to a closed channel fails, and bash 3.2, which is
    # sh on macOS, keeps its bytes in the stdout buffer. A later command
    # substitution then receives them too, so the ownership check below would
    # fail and leave the directory behind. Nothing reaches stdout after this
    # point: flush the buffer into /dev/null. An empty printf writes nothing
    # and would leave the buffer as it is; echo writes and flushes.
    exec >/dev/null
    echo
    if [ -n "$child" ]; then
        kill -TERM "$child" 2>/dev/null || :
        wait "$child" 2>/dev/null || :
        child=''
    fi
    if [ -n "$session" ] && own_session; then
        if ! rm -rf -- "$session"; then
            printf 'systems-broker bootstrap: temporary directory cleanup failed\n' >&2
            result=74
        fi
    fi
    exit "$result"
}
trap cleanup EXIT
# A closed exec channel closes stdout and stderr. Ignore SIGPIPE so a status or
# diagnostic write fails with EPIPE and the script still exits through cleanup.
trap '' PIPE
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
reconcile() {
    [ "$stale_limit" -gt 0 ] || return 0
    find "$1/." ! -name . -prune -name ".systems-broker-$owner-*" -type d -print 2>/dev/null |
    head -n "$stale_limit" |
    while IFS= read -r old; do
        private_dir "$old" || continue
        [ -f "$old/.owner" ] && [ ! -L "$old/.owner" ] || continue
        [ "$(wc -c < "$old/.owner")" -le 512 ] 2>/dev/null || continue
        IFS=' ' read -r mark own phase parent sub nonce extra < "$old/.owner" || continue
        [ "$mark" = SB_SESSION_V1 ] && [ "$own" = "$owner" ] && [ -z "$extra" ] || continue
        case "$nonce" in ''|*[!0-9a-f]*) continue ;; esac
        [ "${#nonce}" -eq 64 ] && [ "$old" = "$1/./.systems-broker-$owner-$nonce" ] || continue
        valid_pid "$parent" || continue
        case "$phase" in
            staging) [ "$sub" = 0 ] || continue ;;
            running) valid_pid "$sub" || continue; process_live "$sub" && continue ;;
            *) continue ;;
        esac
        process_live "$parent" && continue
        rm -rf -- "$old"
    done
}
for base in @BASES@; do
    case "$base" in /*) ;; *) continue ;; esac
    case "$base" in *'
'*) continue ;; esac
    base=$(CDPATH= cd -- "$base" 2>/dev/null && pwd -P) || continue
    trusted_chain "$base" || continue
    reconcile "$base"
    candidate="$base/.systems-broker-$owner-$token"
    if ! mkdir -m 700 -- "$candidate" 2>/dev/null; then continue; fi
    session="$candidate"
    write_marker staging 0
    private_dir "$session" || die 'temporary directory is not private'
    printf '#!/bin/sh\nexit 0\n' > "$session/.exec-check"
    chmod 700 "$session/.exec-check"
    if "$session/.exec-check" >/dev/null 2>&1; then
        rm -f -- "$session/.exec-check"
        break
    fi
    rm -rf -- "$session"
    session=''
done
[ -n "$session" ] || die 'no trusted writable executable deployment directory; configure RemoteDirs for noexec mounts'
artifact_path="$session/broker"
valid_artifact() {
    [ -f "$1" ] && [ ! -L "$1" ] || return 1
    [ "$(wc -c < "$1")" -eq "$size" ] 2>/dev/null || return 1
    if [ "$hash_tool" = sha256sum ]; then
        checksum=$(sha256sum < "$1") || return 1
    else
        checksum=$(shasum -a 256 < "$1") || return 1
    fi
    [ "${checksum%% *}" = "$digest" ]
}
cache_hit=false
if [ "$cache_enabled" = true ]; then
    cache_dir="$cache_requested"
    if [ -z "$cache_dir" ]; then
        [ -n "${HOME:-}" ] || die 'HOME is required for the default cache directory'
        cache_dir="$HOME/.systems-broker-cache-v1"
    fi
    case "$cache_dir" in /*) ;; *) die 'cache directory must be absolute' ;; esac
    case "$cache_dir" in *'
'*) die 'cache directory contains a newline' ;; esac
    cache_parent=${cache_dir%/*}
    [ -n "$cache_parent" ] || cache_parent=/
    cache_parent=$(CDPATH= cd -- "$cache_parent" 2>/dev/null && pwd -P) || die 'cache parent does not exist'
    trusted_chain "$cache_parent" || die 'cache parent directory chain is not trusted'
    cache_dir="$cache_parent/${cache_dir##*/}"
    if mkdir -m 700 -- "$cache_dir" 2>/dev/null; then
        private_dir "$cache_dir" || die 'cache directory is not private'
        printf '%s\n' "$cache_marker" > "$cache_dir/.cache-owner.$token"
        mv -- "$cache_dir/.cache-owner.$token" "$cache_dir/.cache-owner"
    fi
    attempt=0
    while [ ! -f "$cache_dir/.cache-owner" ] && [ "$attempt" -lt 20 ]; do
        sleep 0.05
        attempt=$((attempt + 1))
    done
    private_dir "$cache_dir" || die 'existing cache directory is not private'
    [ -f "$cache_dir/.cache-owner" ] && [ ! -L "$cache_dir/.cache-owner" ] || die 'cache ownership marker missing'
    [ "$(head -c 128 "$cache_dir/.cache-owner")" = "$cache_marker" ] || die 'cache ownership or limits mismatch'
    slot="$cache_dir/slot-$cache_slot"
    if [ -L "$slot" ] || [ -d "$slot" ]; then die 'unsafe cache slot'; fi
    if [ -f "$slot" ] && [ ! -L "$slot" ] && [ -O "$slot" ]; then
        head -c "$((size + 1))" "$slot" > "$artifact_path" || :
        if valid_artifact "$artifact_path"; then cache_hit=true; fi
    fi
fi
if [ "$cache_hit" = true ]; then
    printf 'SB1 CACHE %s\n' "$token"
else
    printf 'SB1 UPLOAD %s\n' "$token"
    set -- head -c "$size"
    if [ "$upload_timeout" -gt 0 ]; then set -- timeout "$upload_timeout" "$@"; fi
    "$@" > "$artifact_path" || die 'artifact upload failed or exceeded target deadline'
fi
valid_artifact "$artifact_path" || die 'remote artifact size or SHA256 mismatch'
chmod 700 "$artifact_path"
if [ "$cache_enabled" = true ] && [ "$cache_hit" = false ]; then
    if [ -L "$slot" ] || [ -d "$slot" ]; then die 'unsafe cache slot'; fi
    if [ -f "$slot" ] && [ ! -L "$slot" ] && [ -O "$slot" ]; then
        rm -f -- "$slot" || die 'cannot evict cache slot'
    fi
    if ! ln "$artifact_path" "$slot" 2>/dev/null; then
        if ! (set -C; cat "$artifact_path" > "$slot") 2>/dev/null; then
            printf 'systems-broker bootstrap: concurrent cache store skipped\n' >&2
        fi
    fi
fi
write_marker launching 0
printf 'SB1 RUN %s\n' "$token"
exec 3<&0
set -- --stdio
if [ "$max_lifetime" != 0s ]; then
    set -- "$@" --max-lifetime "$max_lifetime"
fi
if [ -n "$filesystem_policy" ]; then
    set -- "$@" --filesystem-policy "$filesystem_policy"
fi
if [ -n "$service_policy" ]; then
    set -- "$@" --service-control-policy "$service_policy"
fi
if [ -n "$package_policy" ]; then
    set -- "$@" --package-policy "$package_policy"
fi
if [ -n "$collection_grants" ]; then
    set -- "$@" --collection-grants "$collection_grants"
fi
if [ "$process_control" = true ]; then
    set -- "$@" --allow-process-control
fi
if [ "$process_detail" = true ]; then
    set -- "$@" --allow-process-detail
fi
if [ "$process_icons" = true ]; then
    set -- "$@" --allow-process-icons
fi
if [ "$process_inventory" = true ]; then
    set -- "$@" --allow-process-inventory
fi
if [ "$service_processes" = true ]; then
    set -- "$@" --allow-service-processes
fi
if [ "$logs" = true ]; then
    set -- "$@" --allow-logs
fi
if [ "$device_details" = true ]; then
    set -- "$@" --allow-device-details
fi
if [ "$drive_topology" = true ]; then
    set -- "$@" --allow-drive-topology
fi
if [ "$enclosure_queries" = true ]; then
    set -- "$@" --allow-enclosure-queries
fi
# The broker starts with default SIGPIPE handling; the supervisor keeps ignoring it.
trap - PIPE
"$artifact_path" "$@" <&3 &
child=$!
trap '' PIPE
exec 3<&-
write_marker running "$child"
status=0
wait "$child" || status=$?
child=''
exit "$status"
`
