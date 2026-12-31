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

func posixLifecycle(o *normalizedOptions, artifact *Artifact, token string, gzipSize int64) (string, error) {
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
	// The node waits twice the client's idle limit for one frame or sign of life, so that the
	// client's own limit, which it words, always ends a stalled upload first.
	// The node's timeout only ends what a vanished client leaves behind.
	var receiveSeconds int64
	if artifact.Platform == platformLinux {
		receiveSeconds = int64(o.receiveTimeout() / time.Second)
	}
	assign("receive_timeout", strconv.FormatInt(receiveSeconds, 10))
	assign("min_rate", strconv.FormatInt(o.MinLinkRate, 10))
	assign("gzip_size", strconv.FormatInt(gzipSize, 10))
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
# fail names the cause to the client by a code the client knows, then dies. The
# client never uses the text of the message.
fail() {
    printf 'SB1 FAIL %s %s\n' "$token" "$1"
    die "$2"
}
# space_check sets no_space and succeeds when a failed write was for lack of
# space or quota: the failed command's own error text is the first source; df
# is the second, and a file system with less room than the artifact needs is
# full for it, however much it still shows.
no_space=false
space_check() {
    case "${2:-}" in *'No space left'*|*'uota exceeded'*) no_space=true; return 0 ;; esac
    free=$(df -Pk "$1" 2>/dev/null | { read -r _; read -r _ _ _ left _; printf '%s' "$left"; }) || free=''
    case "$free" in ''|*[!0-9]*) return 1 ;; esac
    if [ "$free" -lt "$((size / 1024 + 64))" ]; then no_space=true; return 0; fi
    return 1
}
require() {
    for utility; do
        command -v "$utility" >/dev/null 2>&1 || fail "TOOL $utility" "$utility is required for remote deployment"
    done
}
require find mkdir chmod mv rm wc head cat
head -c 1 </dev/null >/dev/null 2>&1 || fail 'TOOL head' 'head -c is required for binary transfer'
# The node's limit needs a timeout that works here: the order of its arguments
# differs (old busybox wants -t), and macOS has none. Without one the node sets
# no limit of its own; the client's limits stand.
tmo_flag=''
if [ "$receive_timeout" -gt 0 ]; then
    if command -v timeout >/dev/null 2>&1 && timeout 5 true >/dev/null 2>&1; then
        :
    elif command -v timeout >/dev/null 2>&1 && timeout -t 5 true >/dev/null 2>&1; then
        tmo_flag=-t
    else
        receive_timeout=0
    fi
fi
if [ "$stale_limit" -gt 0 ]; then
    ps -p "$$" >/dev/null 2>&1 || fail 'TOOL ps' 'ps -p is required for stale reconciliation; configure DisableReconcile'
fi
if [ "$cache_enabled" = true ]; then require ln cat sleep; fi
if command -v sha256sum >/dev/null 2>&1; then
    hash_tool=sha256sum
elif command -v shasum >/dev/null 2>&1; then
    hash_tool=shasum
else
    fail 'TOOL sha256sum' 'sha256sum or shasum is required for remote integrity verification'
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
    if ! err=$(LC_ALL=C mkdir -m 700 -- "$candidate" 2>&1); then space_check "$base" "$err" || :; continue; fi
    session="$candidate"
    if ! err=$(write_marker staging 0 2>&1); then
        space_check "$base" "$err" || :
        rm -rf -- "$session"
        session=''
        continue
    fi
    private_dir "$session" || fail UNSAFE 'temporary directory is not private'
    if ! err=$(printf '#!/bin/sh\nexit 0\n' | LC_ALL=C cat 2>&1 > "$session/.exec-check"); then
        space_check "$base" "$err" || :
        rm -rf -- "$session"
        session=''
        continue
    fi
    chmod 700 "$session/.exec-check"
    if "$session/.exec-check" >/dev/null 2>&1; then
        rm -f -- "$session/.exec-check"
        break
    fi
    rm -rf -- "$session"
    session=''
done
if [ -z "$session" ]; then
    if [ "$no_space" = true ]; then fail NOSPACE 'no space left in any deployment directory'; fi
    fail NODIR 'no trusted writable executable deployment directory; configure RemoteDirs for noexec mounts'
fi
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
# write_failed names why a write to the session directory failed: no space
# left, when df says that the directory's file system has none, else a refusal.
write_failed() {
    if space_check "$session" "${1:-}"; then fail NOSPACE 'no space left for the artifact'; fi
    fail WRITE 'writing the artifact failed'
}
# read_with reads exactly $2 bytes of stdin with the reader $1 and no more.
read_with() {
    case "$1" in
        head) LC_ALL=C head -c "$2" ;;
        dd) LC_ALL=C dd "bs=$2" count=1 iflag=fullblock 2>/dev/null ;;
        *) return 1 ;;
    esac
}
# probe_frame proves the reader $1 on one frame of $2 bytes in a pipe that holds
# the frame and more after it: the header, the data and the bytes after them
# must come out exactly, and the bytes after the frame must be left alone.
# Several tools read ahead (busybox and BSD head) or return short (dd).
probe_frame() {
    probe_header=$(printf 'D%07d' "$2")
    : > "$session/.probe.out" 2>/dev/null || return 1
    {
        printf '%s' "$probe_header"
        head -c "$2" "$session/.probe.data"
        printf 'TRAILER-K0000000'
    } | {
        # The reader starts when the pipe already holds the frame and what
        # follows it: read ahead shows only when there is something to take.
        sleep 0.05 2>/dev/null || sleep 1 || :
        got=$(read_with "$1" 8) && [ "$got" = "$probe_header" ] || exit 1
        read_with "$1" "$2" > "$session/.probe.out" || exit 1
        rest=$(cat) && [ "$rest" = 'TRAILER-K0000000' ] || exit 1
    } || return 1
    have=$(wc -c < "$session/.probe.out" 2>/dev/null) || return 1
    [ "$((have))" -eq "$2" ]
}
# probe_reader: the reader $1 is exact for the smallest, a middle and the
# biggest frame (read ahead can depend on the size).
probe_reader() {
    command -v "$1" >/dev/null 2>&1 || return 1
    probe_frame "$1" 8 && probe_frame "$1" 4096 && probe_frame "$1" 262144
}
# choose_reader sets reader to head, dd or none: the first that is proven. With
# none, the upload is one stream that one reader takes, as it always was.
choose_reader() {
    reader=none
    # The proof needs sleep, to let a pipe fill before the reader starts.
    command -v sleep >/dev/null 2>&1 || return 0
    printf '%0262144d' 0 > "$session/.probe.data" 2>/dev/null || return 0
    have=$(wc -c < "$session/.probe.data" 2>/dev/null) || have=0
    if [ "$((have))" -eq 262144 ]; then
        if probe_reader head; then
            reader=head
        elif probe_reader dd; then
            reader=dd
        fi
    fi
    rm -f -- "$session/.probe.data" "$session/.probe.out"
}
# receive reads exactly $2 bytes of stdin into the file $1, in chunks, and says
# after each chunk how many bytes are in the file: bytes that ARRIVED, not
# bytes that the client sent. A chunk that does not arrive within the receive
# timeout, or a stdin that ends early, ends the script with a code. A node that
# has no exact reader takes one stream instead (receive_stream).
receive() {
    destination=$1
    total=$2
    received=0
    : > "$destination" || write_failed
    while [ "$received" -lt "$total" ]; do
        # A frame is an 8 byte header and then its data: D and 7 digits of
        # length, or K and zeros, a sign of life that the client sends while it
        # waits for its place or its pacing.
        case "$reader" in
            head) set -- head -c 8 ;;
            *) set -- dd bs=8 count=1 iflag=fullblock ;;
        esac
        if [ "$receive_timeout" -gt 0 ]; then set -- timeout $tmo_flag "$receive_timeout" "$@"; fi
        status=0
        header=$(LC_ALL=C "$@" 2>/dev/null) || status=$?
        case "$status" in
            0) ;;
            124|137|143) fail "STALL $receive_timeout 0" 'no data from the client before the receive deadline' ;;
            *) fail CLOSED 'the upload ended early' ;;
        esac
        case "$header" in
            K0000000) continue ;;
            D[0-9][0-9][0-9][0-9][0-9][0-9][0-9]) ;;
            *) fail CLOSED 'the upload ended early' ;;
        esac
        want=${header#D}
        while :; do case "$want" in 0?*) want=${want#0} ;; *) break ;; esac; done
        [ "$want" -gt 0 ] && [ "$want" -le 262144 ] && [ "$want" -le "$((total - received))" ] ||
            fail CLOSED 'the upload ended early'
        # A block has the receive limit and the time that it takes at the
        # slowest link that must not stall: the client uses the same rule.
        case "$reader" in
            head) set -- head -c "$want" ;;
            *) set -- dd "bs=$want" count=1 iflag=fullblock ;;
        esac
        block_limit=$((receive_timeout + want / min_rate + 1))
        if [ "$receive_timeout" -gt 0 ]; then set -- timeout $tmo_flag "$block_limit" "$@"; fi
        status=0
        LC_ALL=C "$@" 2>"$session/.err" >> "$destination" || status=$?
        case "$status" in
            0) ;;
            124|137|143) fail "STALL $block_limit $want" 'no data from the client before the receive deadline' ;;
            *) write_failed "$(head -c 200 "$session/.err" 2>/dev/null)" ;;
        esac
        received=$((received + want))
        printf 'SB1 PROGRESS %s %s\n' "$token" "$received"
    done
    # A frame that ended early has no header after it, so the loop above ends
    # with CLOSED; the last frame is measured here, once, not once per frame.
    have=$(wc -c < "$destination") || fail WRITE 'cannot measure the received data'
    [ "$((have))" -eq "$total" ] || fail CLOSED 'the upload ended early'
}
# receive_stream takes the whole upload as one stream with one reader, and
# reports no progress: the client's limits stand (a node whose readers cannot
# be proven exact).
receive_stream() {
    : > "$1" || write_failed
    status=0
    LC_ALL=C head -c "$2" 2>"$session/.err" > "$1" || status=$?
    [ "$status" -eq 0 ] || write_failed "$(head -c 200 "$session/.err" 2>/dev/null)"
    have=$(wc -c < "$1") || fail WRITE 'cannot measure the received data'
    [ "$((have))" -eq "$2" ] || fail CLOSED 'the upload ended early'
}
cache_hit=false
if [ "$cache_enabled" = true ]; then
    cache_dir="$cache_requested"
    if [ -z "$cache_dir" ]; then
        [ -n "${HOME:-}" ] || fail CACHE 'HOME is required for the default cache directory'
        cache_dir="$HOME/.systems-broker-cache-v1"
    fi
    case "$cache_dir" in /*) ;; *) fail CACHE 'cache directory must be absolute' ;; esac
    case "$cache_dir" in *'
'*) fail CACHE 'cache directory contains a newline' ;; esac
    cache_parent=${cache_dir%/*}
    [ -n "$cache_parent" ] || cache_parent=/
    cache_parent=$(CDPATH= cd -- "$cache_parent" 2>/dev/null && pwd -P) || fail CACHE 'cache parent does not exist'
    trusted_chain "$cache_parent" || fail CACHE 'cache parent directory chain is not trusted'
    cache_dir="$cache_parent/${cache_dir##*/}"
    if mkdir -m 700 -- "$cache_dir" 2>/dev/null; then
        private_dir "$cache_dir" || fail CACHE 'cache directory is not private'
        printf '%s\n' "$cache_marker" > "$cache_dir/.cache-owner.$token"
        mv -- "$cache_dir/.cache-owner.$token" "$cache_dir/.cache-owner"
    fi
    attempt=0
    while [ ! -f "$cache_dir/.cache-owner" ] && [ "$attempt" -lt 20 ]; do
        sleep 0.05
        attempt=$((attempt + 1))
    done
    private_dir "$cache_dir" || fail CACHE 'existing cache directory is not private'
    [ -f "$cache_dir/.cache-owner" ] && [ ! -L "$cache_dir/.cache-owner" ] || fail CACHE 'cache ownership marker missing'
    [ "$(head -c 128 "$cache_dir/.cache-owner")" = "$cache_marker" ] || fail CACHE 'cache ownership or limits mismatch'
    slot="$cache_dir/slot-$cache_slot"
    if [ -L "$slot" ] || [ -d "$slot" ]; then fail CACHE 'unsafe cache slot'; fi
    if [ -f "$slot" ] && [ ! -L "$slot" ] && [ -O "$slot" ]; then
        head -c "$((size + 1))" "$slot" > "$artifact_path" || :
        if valid_artifact "$artifact_path"; then cache_hit=true; fi
    fi
fi
if [ "$cache_hit" = true ]; then
    printf 'SB1 CACHE %s\n' "$token"
else
    # The client sends gzip when it holds a smaller form and this node has a
    # gzip that works; else the artifact itself. The SHA-256 and size are of the
    # unpacked bytes, and unpacking writes at most size+1 bytes.
    encoding=raw
    wire=$size
    if [ "$gzip_size" -gt 0 ] && command -v gzip >/dev/null 2>&1 &&
        [ "$(printf 'sb' | gzip -c 2>/dev/null | gzip -dc 2>/dev/null)" = sb ]; then
        encoding=gzip
        wire=$gzip_size
    fi
    choose_reader
    if [ "$reader" = none ]; then
        printf 'SB1 UPLOAD %s %s %s stream\n' "$token" "$encoding" "$wire"
        receive() { receive_stream "$@"; }
    else
        printf 'SB1 UPLOAD %s %s %s\n' "$token" "$encoding" "$wire"
    fi
    if [ "$encoding" = gzip ]; then
        packed_path="$session/broker.gz"
        receive "$packed_path" "$wire"
        status=0
        gzip -dc < "$packed_path" 2>/dev/null | LC_ALL=C head -c "$((size + 1))" > "$artifact_path" 2> "$session/.err" || status=$?
        rm -f -- "$packed_path"
        [ "$status" -eq 0 ] || write_failed "$(head -c 200 "$session/.err" 2>/dev/null)"
    else
        receive "$artifact_path" "$wire"
    fi
fi
valid_artifact "$artifact_path" || fail INTEGRITY 'remote artifact size or SHA256 mismatch'
chmod 700 "$artifact_path"
if [ "$cache_enabled" = true ] && [ "$cache_hit" = false ]; then
    if [ -L "$slot" ] || [ -d "$slot" ]; then fail CACHE 'unsafe cache slot'; fi
    if [ -f "$slot" ] && [ ! -L "$slot" ] && [ -O "$slot" ]; then
        rm -f -- "$slot" || fail CACHE 'cannot evict cache slot'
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
