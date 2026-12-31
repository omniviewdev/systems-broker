package bootstrap

import (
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

func posixLifecycle(o *normalizedOptions, artifact *Artifact, token string, gzipSize int64) string {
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
	assign("upload_timeout", strconv.FormatInt(int64((o.UploadTimeout+time.Second-1)/time.Second), 10))
	assign("min_rate", strconv.FormatInt(o.MinLinkRate, 10))
	assign("gzip_size", strconv.FormatInt(gzipSize, 10))
	assign("max_lifetime", o.MaxSessionDuration.String())
	assign("stale_limit", strconv.Itoa(o.StaleLimit))
	assign("keep_enabled", strconv.FormatBool(o.Keep.Enabled))
	assign("keep_ref", o.Keep.Reference)
	assign("client_now", strconv.FormatInt(o.clientNow().Unix(), 10))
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
	body := strings.ReplaceAll(posixLifecycleBody, "@BASES@", bases)
	body = strings.ReplaceAll(body, "@TRUST@", posixTrustFunctions)
	// With the option off the script holds no word about the kept directory: a
	// start touches neither it nor the home beyond what it always did.
	kept := [4]string{}
	if o.Keep.Enabled {
		kept = [4]string{posixKeptFunctions + posixKeptLifecycle, posixKeptStart, posixKeptStoreStep, posixKeptSay}
	}
	body = strings.ReplaceAll(body, "@KEPT@", kept[0])
	body = strings.ReplaceAll(body, "@KEPT_START@", kept[1])
	body = strings.ReplaceAll(body, "@KEPT_STORE@", kept[2])
	body = strings.ReplaceAll(body, "@KEPT_SAY@", kept[3])
	b.WriteString(body)
	return b.String()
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
if command -v sha256sum >/dev/null 2>&1; then
    hash_tool=sha256sum
elif command -v shasum >/dev/null 2>&1; then
    hash_tool=shasum
else
    fail 'TOOL sha256sum' 'sha256sum or shasum is required for remote integrity verification'
fi
@TRUST@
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
    stream_to=$1
    stream_total=$2
    : > "$stream_to" || write_failed
    # The node's own limit is the absolute upload limit and a little more, so
    # that a cut network does not leave this script and its directory behind.
    # Where timeout does not work (macOS) there is none.
    stream_limit=$((upload_timeout + 5))
    set -- head -c "$stream_total"
    if [ "$receive_timeout" -gt 0 ]; then set -- timeout $tmo_flag "$stream_limit" "$@"; fi
    status=0
    LC_ALL=C "$@" 2>"$session/.err" > "$stream_to" || status=$?
    case "$status" in
        0) ;;
        124|137|143) fail "STALL $stream_limit $stream_total" 'no data from the client before the upload limit' ;;
        *) write_failed "$(head -c 200 "$session/.err" 2>/dev/null)" ;;
    esac
    have=$(wc -c < "$stream_to") || fail WRITE 'cannot measure the received data'
    [ "$((have))" -eq "$stream_total" ] || fail CLOSED 'the upload ended early'
}
@KEPT@
cache_hit=false
@KEPT_START@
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
    valid_artifact "$artifact_path" || fail INTEGRITY 'remote artifact size or SHA256 mismatch'
    chmod 700 "$artifact_path"
@KEPT_STORE@
fi
chmod 700 "$artifact_path"
@KEPT_SAY@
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
# The client reads this from stderr, whatever the server does with the channel.
printf 'SB1 EXIT %s %s\n' "$token" "$status" >&2
exit "$status"
`
