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
	// The node waits twice the client's idle limit for its file to grow, so that
	// the client's own limit, which it words, always ends a stalled upload first.
	// The node's limit only ends what a vanished client leaves behind.
	assign("receive_timeout", strconv.FormatInt(int64(o.receiveTimeout()/time.Second), 10))
	assign("upload_timeout", strconv.FormatInt(int64((o.UploadTimeout+time.Second-1)/time.Second), 10))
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
require find mkdir chmod mv rm wc head cat sleep
head -c 1 </dev/null >/dev/null 2>&1 || fail 'TOOL head' 'head -c is required for binary transfer'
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
            # The supervisor ended between the start of the broker and the note of
            # its pid: the broker's pid is not known, so a fresh directory may be
            # a broker's. Where the SSH server closes the input of a session
            # when it ends (OpenSSH does; not proven for every server), a broker
            # whose supervisor is gone ends with it, so an old directory is
            # nobody's. A find without -mmin leaves it, as before.
            launching) [ "$sub" = 0 ] || continue; [ -n "$(find "$old/.owner" -mmin +60 2>/dev/null)" ] || continue ;;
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
# receive takes exactly $2 bytes of stdin into the file $1 with one head -c,
# which runs in the background while this shell watches the file. A status line
# says how big the file is, when it grew, at most four times a second: bytes
# that ARRIVED on the node, never bytes that the client sent. The idle limit is
# that the file does not grow for receive_timeout seconds once it has begun; the
# absolute limit is the upload limit and a little more, which also covers a
# client that is gone before its first byte. Either ends the reader here, so
# nothing of an upload stays behind.
#
# No reader has to be exact: the client sends NOTHING after the last byte until
# the node says RUN (or its next status line), so a head that reads ahead has
# nothing after the artifact to take from the broker.
receive() {
    destination=$1
    total=$2
    : > "$destination" || write_failed
    # A background command reads /dev/null unless its input is a descriptor that
    # the shell has duplicated before: "<&0" would give it the null device.
    exec 4<&0
    LC_ALL=C head -c "$total" <&4 > "$destination" 2> "$session/.err" &
    child=$!
    exec 4<&-
    seen=0
    reported=0
    idle_ms=0
    spent_ms=0
    since_ms=250
    # The first look comes after 50 ms, later ones every 250 ms; a sleep that
    # takes whole seconds only gives one look a second.
    nap_ms=50
    nap_text=0.05
    first_look=true
    idle_limit=$((receive_timeout * 1000))
    absolute_limit=$(((upload_timeout + 5) * 1000))
    while kill -0 "$child" 2>/dev/null; do
        sleep "$nap_text" 2>/dev/null || { nap_ms=1000; nap_text=1; sleep 1; }
        spent_ms=$((spent_ms + nap_ms))
        since_ms=$((since_ms + nap_ms))
        have=$(wc -c < "$destination") || fail WRITE 'cannot measure the received data'
        have=$((have))
        if [ "$have" -gt "$seen" ]; then
            idle_ms=0
            # The last stretch is polled quickly, so that the end is seen soon.
            if [ "$((total - have))" -le "$(((have - seen) * 2))" ] && [ "$nap_ms" -eq 250 ]; then
                nap_text=0.05
                nap_ms=50
            fi
            seen=$have
            if [ "$since_ms" -ge 250 ]; then
                printf 'SB1 PROGRESS %s %s\n' "$token" "$seen"
                reported=$seen
                since_ms=0
            fi
        elif [ "$seen" -gt 0 ]; then
            idle_ms=$((idle_ms + nap_ms))
        fi
        if [ "$receive_timeout" -gt 0 ] && [ "$idle_ms" -ge "$idle_limit" ]; then
            kill "$child" 2>/dev/null || :
            wait "$child" 2>/dev/null || :
            child=''
            fail "STALL $receive_timeout 0" 'no data from the client before the receive deadline'
        fi
        if [ "$spent_ms" -ge "$absolute_limit" ]; then
            kill "$child" 2>/dev/null || :
            wait "$child" 2>/dev/null || :
            child=''
            fail "STALL $((upload_timeout + 5)) 0" 'no data from the client before the upload limit'
        fi
        if [ "$first_look" = true ] && [ "$nap_ms" -eq 50 ]; then
            first_look=false
            nap_ms=250
            nap_text=0.25
        fi
    done
    status=0
    wait "$child" || status=$?
    child=''
    [ "$status" -eq 0 ] || write_failed "$(head -c 200 "$session/.err" 2>/dev/null)"
    have=$(wc -c < "$destination") || fail WRITE 'cannot measure the received data'
    have=$((have))
    [ "$have" -eq "$total" ] || fail CLOSED 'the upload ended early'
    # The last word of the upload is the node's: the whole file is here.
    [ "$reported" -eq "$have" ] || printf 'SB1 PROGRESS %s %s\n' "$token" "$have"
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
    printf 'SB1 UPLOAD %s %s %s\n' "$token" "$encoding" "$wire"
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
# What stderr says after this line is the broker's own.
printf 'SB1 BROKER %s\n' "$token" >&2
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
