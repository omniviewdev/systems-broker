package bootstrap

import "strings"

// posixTrustFunctions are the checks that every script of this package makes
// before it uses a directory of the account.
const posixTrustFunctions = `# space_check sets no_space and succeeds when a failed write was for lack of
# space or quota: the failed command's own error text is the first source; df
# is the second, and a file system with less room than the artifact needs is
# full for it, however much it still shows.
no_space=false
space_check() {
    case "${2:-}" in *'No space left'*|*'uota exceeded'*) no_space=true; return 0 ;; esac
    free=$(df -Pk "$1" 2>/dev/null | { read -r _; read -r _ _ _ left _; printf '%s' "$left"; }) || free=''
    case "$free" in ''|*[!0-9]*) return 1 ;; esac
    if [ "$free" -lt "$((${size:-0} / 1024 + 64))" ]; then no_space=true; return 0; fi
    return 1
}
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
`

// posixKeptFunctions work on the kept directory $HOME/.systems-broker-kept-v1.
// They expect token, keep_ref and client_now to be set, and kept_create and
// kept_repair to be true or false.
//
// The kept directory is entered once, with cd -P, and every later name is
// relative to that working directory: a path that is swapped for a symlink
// after the checks cannot send a write or a removal elsewhere, because the
// shell holds the directory itself. What the directory holds:
//
//	.marker            SB_KEPT_V1, written when the directory is made
//	bin-<sha256>       the broker, mode 0700, one file per version
//	ref-<id>           one reference per program and installation:
//	                   "SB_REF_V1 <sha256> <seconds>", the version it uses
//	                   and the client's time of its last use
//	.new.<token>.*     a file on its way, renamed into place or removed
//
// A start writes its own reference BEFORE it looks at the copy, and a prune
// lists the copies BEFORE it lists the references; so a copy that a prune sees
// has its reference in the later list. A reference expires only when the
// node's file time and the time that the client wrote both say 30 days; a
// reference with an implausible written time is judged by the node alone; a
// reference of a newer format is never judged, and then no copy is removed.
const posixKeptFunctions = `kept_name=.systems-broker-kept-v1
kept_marker=SB_KEPT_V1
kept_valid_sha() {
    case "$1" in ''|*[!0-9a-f]*) return 1 ;; esac
    [ "${#1}" -eq 64 ]
}
kept_valid_id() {
    case "$1" in ''|*[!0-9a-f]*) return 1 ;; esac
    [ "${#1}" -eq 32 ]
}
kept_marker_ok() {
    [ -f .marker ] && [ ! -L .marker ] && [ "$(head -c 64 .marker 2>/dev/null)" = "$kept_marker" ]
}
# kept_why names why a write in directory $1 failed, with the failed command's
# error text as $2: no space left, or a refusal.
kept_why() {
    if space_check "$1" "${2:-}"; then printf NOSPACE; else printf WRITE; fi
}
# kept_all_ours succeeds when the working directory holds only regular files
# of the account with the exact name forms of this program: what a start that
# was cut before it wrote the marker leaves. Anything else is not ours.
kept_all_ours() {
    find . ! -name . -prune -print 2>/dev/null | head -n 4097 | {
        count=0
        while IFS= read -r entry; do
            count=$((count + 1))
            [ "$count" -le 4096 ] || exit 1
            name=${entry#./}
            case "$name" in
                bin-*) kept_valid_sha "${name#bin-}" || exit 1 ;;
                ref-*) kept_valid_id "${name#ref-}" || exit 1 ;;
                .marker) ;;
                .marker.*) kept_valid_sha "${name#.marker.}" || exit 1 ;;
                .new.*.ref|.new.*.bin) middle=${name#.new.}; kept_valid_sha "${middle%.*}" || exit 1 ;;
                *) exit 1 ;;
            esac
            { [ -f "$entry" ] && [ ! -L "$entry" ] && [ -O "$entry" ]; } || exit 1
        done
        exit 0
    }
}
# kept_enter makes the kept directory the working directory, or sets
# kept_fail to NOHOME, UNSAFE, ABSENT (it does not exist and kept_create is not
# true), NOSPACE or WRITE. The home is resolved to its physical path and its
# chain must be trusted; the directory must be no symlink, owned by the
# account, mode 0700 and hold the marker, or be one that only a cut start
# could have left (kept_all_ours), where the marker is written again when
# kept_create or kept_repair is true.
kept_enter() {
    kept_fail=''
    [ -n "${HOME:-}" ] || { kept_fail=NOHOME; return 1; }
    case "$HOME" in /*) ;; *) kept_fail=NOHOME; return 1 ;; esac
    case "$HOME" in *'
'*) kept_fail=NOHOME; return 1 ;; esac
    kept_home=$(CDPATH= cd -P -- "$HOME" 2>/dev/null && pwd -P) || { kept_fail=NOHOME; return 1; }
    case "$kept_home" in /|*'
'*) kept_fail=NOHOME; return 1 ;; esac
    trusted_chain "$kept_home" || { kept_fail=UNSAFE; return 1; }
    kept_dir="$kept_home/$kept_name"
    if [ -L "$kept_dir" ]; then kept_fail=UNSAFE; return 1; fi
    if [ ! -e "$kept_dir" ]; then
        [ "$kept_create" = true ] || { kept_fail=ABSENT; return 1; }
        err=$(LC_ALL=C mkdir -m 700 -- "$kept_dir" 2>&1) || :
        if [ ! -d "$kept_dir" ]; then
            kept_fail=$(kept_why "$kept_home" "$err")
            return 1
        fi
    fi
    cd -P -- "$kept_dir" 2>/dev/null || { kept_fail=UNSAFE; return 1; }
    [ "$(pwd -P)" = "$kept_dir" ] || { kept_fail=UNSAFE; return 1; }
    private_dir . || { kept_fail=UNSAFE; return 1; }
    if ! kept_marker_ok; then
        kept_all_ours || { kept_fail=UNSAFE; return 1; }
        if [ "$kept_create" = true ] || [ "$kept_repair" = true ]; then
            if ! err=$( { printf '%s\n' "$kept_marker" > ".marker.$token" && mv -f -- ".marker.$token" .marker; } 2>&1 ); then
                rm -f -- ".marker.$token"
                kept_fail=$(kept_why . "$err")
                return 1
            fi
        fi
    fi
    return 0
}
# kept_bins prints the SHA-256 of each well-formed bin-<sha256> name, at most 64.
kept_bins() {
    find . ! -name . -prune -name 'bin-*' -print 2>/dev/null | head -n 64 |
    while IFS= read -r entry; do
        hex=${entry#./bin-}
        if [ "$entry" = "./bin-$hex" ] && kept_valid_sha "$hex"; then printf '%s\n' "$hex"; fi
    done
}
# kept_ref_read reads the first line of the small file $1 into mark, sha,
# stamp and extra. It is only called for a file of at most 200 bytes.
kept_ref_read() {
    line=''
    IFS= read -r line < "$1" 2>/dev/null || :
    set -f
    IFS=' '
    set -- $line
    unset IFS
    set +f
    mark=${1:-}; sha=${2:-}; stamp=${3:-}; extra=${4:-}
}
# kept_ref_name succeeds for ./ref-<32 hex>, a regular file, no symlink.
kept_ref_name() {
    id=${1#./ref-}
    [ "$1" = "./ref-$id" ] && kept_valid_id "$id" && [ -f "$1" ] && [ ! -L "$1" ]
}
# kept_ref_valid: the fields of kept_ref_read are a reference of format 1.
kept_ref_valid() {
    [ "$mark" = SB_REF_V1 ] && [ -z "$extra" ] && kept_valid_sha "$sha" || return 1
    case "$stamp" in ''|*[!0-9]*) return 1 ;; esac
    [ "${#stamp}" -le 12 ]
}
# kept_client_old: the written time says 30 days, or is in the future.
kept_client_old() {
    case "$client_now" in ''|*[!0-9]*) return 1 ;; esac
    [ "$stamp" -gt $((client_now + 86400)) ] || [ $((client_now - stamp)) -gt 2592000 ]
}
# kept_refs prints the version of each live reference, one per line. It prints
# TRUNCATED when there are still more than 1000 references after the expired
# ones (at most 1000 are judged per start) were removed.
# Oversize references (over 200 bytes) are never read: they name nothing, and
# the node's file time alone expires them. A reference of a newer format is
# never judged: it prints UNKNOWNREF, and no copy may be pruned. With
# kept_expire true a reference that the node's file time AND the written time
# both call older than 30 days is removed; a malformed one is judged by the
# node's file time alone. Few programs run, however many references there are.
kept_refs() {
    if [ "$kept_expire" = true ]; then
        find . ! -name . -prune -name 'ref-*' -size +200c -mtime +30 -exec rm -f -- {} + 2>/dev/null || :
        # Age is judged before the count, for at most 1000 references of this
        # start, and one rm removes them: the rest goes at the next start.
        gone=$(find . ! -name . -prune -name 'ref-*' -size -201c -mtime +30 -print 2>/dev/null | head -n 1000 |
        while IFS= read -r entry; do
            kept_ref_name "$entry" || continue
            kept_ref_read "$entry"
            # (pattern) is the form that bash 3.2 (macOS) parses inside $( ).
            case "$mark" in (SB_REF_V1) ;; (SB_REF_V[0-9]*) continue ;; esac
            if kept_ref_valid && ! kept_client_old; then continue; fi
            printf ' %s' "$entry"
        done)
        [ -z "$gone" ] || rm -f -- $gone
    fi
    total=$(find . ! -name . -prune -name 'ref-*' -print 2>/dev/null | head -n 1001 | wc -l)
    if [ "$total" -gt 1000 ]; then printf 'TRUNCATED\n'; return 0; fi
    find . ! -name . -prune -name 'ref-*' -size -201c -print 2>/dev/null |
    while IFS= read -r entry; do
        kept_ref_name "$entry" || continue
        kept_ref_read "$entry"
        case "$mark" in SB_REF_V1) ;; SB_REF_V[0-9]*) printf 'UNKNOWNREF\n'; continue ;; esac
        if kept_ref_valid; then printf '%s\n' "$sha"; fi
    done
}
# kept_remove_entry removes a file of the kept directory: a symlink is
# unlinked, never followed, and a directory is left alone.
kept_remove_entry() {
    rm -f -- "$1" 2>/dev/null || :
}
# kept_prune removes the copies that no live reference names, and the files
# on their way that an old start left. It lists the copies first and the
# references second. It removes no copy when it could not read every
# reference, and says so in prune_note when there were too many.
prune_note=''
kept_prune() {
    pruned_bins=$(kept_bins)
    pruned_refs=$(kept_refs)
    case "$pruned_refs" in
        *TRUNCATED*) prune_note=MANYREFS ;;
        *UNKNOWNREF*) ;;
        *)
            for sha in $pruned_bins; do
                case "$pruned_refs" in *"$sha"*) continue ;; esac
                kept_remove_entry "./bin-$sha"
            done ;;
    esac
    find . ! -name . -prune -name '.new.*' -mmin +60 -exec rm -f -- {} + 2>/dev/null || :
}
# kept_count sets kept_ours and kept_others: the copies of this version and
# of other versions that the directory holds.
kept_count() {
    kept_ours=0
    kept_others=0
    for sha in $(kept_bins); do
        # A copy is a regular file: a directory or a symlink of that name is not one.
        if [ ! -f "./bin-$sha" ] || [ -L "./bin-$sha" ]; then continue; fi
        # A copy of this version has this version's size: another size is no copy of it
        # (a file that cannot be removed or replaced, as a mount), as a check says.
        if [ "$sha" = "$digest" ] && [ "$(($(wc -c < "./bin-$sha")))" -eq "$size" ]; then
            kept_ours=1
        else
            kept_others=$((kept_others + 1))
        fi
    done
}
`

// posixKeptLifecycle is what the deployment script does with the kept
// directory. The functions run in a subshell, whose working directory is the
// kept directory, and answer by their exit status and by the file kept_out.
const posixKeptLifecycle = `# kept_note writes the result of a step: outcome, reason or -, copies of this
# version (0 or 1) and of other versions.
kept_note() {
    printf '%s %s %s %s\n' "$1" "$2" "$3" "$4" > "$kept_out"
}
# kept_notstored says why nothing was kept, with the copies that the
# directory truthfully holds.
kept_notstored() {
    kept_count
    kept_note notstored "$1" "$kept_ours" "$kept_others"
}
# kept_usable: a regular file, no symlink, owned by the account, no write right
# for group or others, and no other name for it.
kept_usable() {
    [ -f "$1" ] && [ ! -L "$1" ] && [ -O "$1" ] &&
    [ "$(find "$1" -prune -type f ! -perm -0020 ! -perm -0002 -links 1 -print 2>/dev/null)" = "$1" ]
}
# kept_try writes this installation's reference, then reuses the copy of this
# version when it is usable and its private copy in the session directory
# verifies; a reference that cannot be written does not stop a copy that
# passes every check, but then nothing is pruned. Exit 0: reused (the verified
# artifact is in place). Exit 10: not reused (a copy that failed a check is
# removed). Exit 20: not kept.
kept_try() {
    set +e
    kept_create=false
    kept_repair=true
    if ! kept_enter; then
        # No directory yet: there is no copy, and nothing is made until one is stored.
        if [ "$kept_fail" = ABSENT ]; then kept_note pending - 0 0; exit 10; fi
        kept_note notstored "$kept_fail" 0 0
        exit 20
    fi
    replaced=-
    if [ -e "bin-$digest" ] || [ -L "bin-$digest" ]; then
        if kept_usable "bin-$digest" &&
            head -c "$((size + 1))" "bin-$digest" > "$artifact_path" 2>/dev/null &&
            valid_artifact "$artifact_path"; then
            # The reference is written for a copy that is there and verified; a
            # reference that cannot be written does not stop it, but then
            # nothing is pruned.
            if kept_ref_write; then kept_prune; fi
            kept_count
            kept_note reused "${prune_note:--}" "$kept_ours" "$kept_others"
            exit 0
        fi
        rm -f -- "$artifact_path"
        kept_remove_entry "bin-$digest"
        # A directory under the copy's name is not ours to move a file into.
        if [ -e "bin-$digest" ] || [ -L "bin-$digest" ]; then kept_notstored UNSAFE; exit 20; fi
        replaced=BADCOPY
    fi
    kept_note pending "$replaced" 0 0
    exit 10
}
# kept_ref_write moves this installation's reference to this version, through a
# file on its way and a rename. A reference name that is a symlink or a
# directory is removed first, so that the rename never follows it.
# kept_ref_reason is the word for a reference that could not be written.
kept_ref_reason() {
    if [ "$ref_err" = ISDIR ]; then printf UNSAFE; else kept_why . "$ref_err"; fi
}
kept_ref_write() {
    kept_ref_stage && kept_ref_place
}
# kept_ref_stage writes the reference to a file on its way.
kept_ref_stage() {
    ref_err=''
    kept_valid_id "$keep_ref" || return 1
    if ! ref_err=$( { printf 'SB_REF_V1 %s %s\n' "$digest" "$client_now" > ".new.$token.ref"; } 2>&1 ); then
        rm -f -- ".new.$token.ref"
        return 1
    fi
}
# kept_ref_place renames the staged reference over the reference's name.
kept_ref_place() {
    if [ -L "ref-$keep_ref" ]; then rm -f -- "ref-$keep_ref"; fi
    if [ -d "ref-$keep_ref" ] && ! rmdir -- "ref-$keep_ref" 2>/dev/null; then
        # Never move a file into a directory that holds the name.
        rm -f -- ".new.$token.ref"
        ref_err=ISDIR
        return 1
    fi
    if ! ref_err=$(LC_ALL=C mv -f -- ".new.$token.ref" "ref-$keep_ref" 2>&1); then
        rm -f -- ".new.$token.ref"
        return 1
    fi
}
# kept_tidy removes a kept directory that holds nothing but its marker: a start
# that kept nothing leaves nothing.
kept_tidy() {
    [ -z "$(find . ! -name . -prune ! -name .marker -print 2>/dev/null | head -n 1)" ] || return 0
    rm -f -- .marker
    cd /
    rmdir -- "$kept_dir" 2>/dev/null || :
}
# kept_giveup ends a store that kept nothing, with the reason $1.
kept_giveup() {
    rm -f -- ".new.$token.bin" ".new.$token.ref"
    kept_notstored "$1"
    kept_tidy
    exit 20
}
# kept_store keeps the verified artifact: it re-enters the directory, because
# a long upload may have changed it, writes the reference again, copies the
# artifact to a file on its way, and renames that over the copy's name.
kept_store() {
    set +e
    kept_create=true
    kept_repair=true
    if ! kept_enter; then kept_note notstored "$kept_fail" 0 0; exit 20; fi
    if ! kept_ref_stage; then kept_giveup "$(kept_ref_reason)"; fi
    if [ -L "bin-$digest" ]; then kept_remove_entry "bin-$digest"; fi
    if [ -d "bin-$digest" ]; then kept_giveup UNSAFE; fi
    # Keep a margin: filling the home of the account is not what a kept copy is for.
    free=$(df -Pk . 2>/dev/null | { read -r _; read -r _ _ _ left _; printf '%s' "$left"; }) || free=''
    case "$free" in
        ''|*[!0-9]*) ;;
        *) if [ "$free" -lt "$((size / 1024 + 1024))" ]; then kept_giveup NOSPACE; fi ;;
    esac
    if ! err=$(LC_ALL=C head -c "$((size + 1))" "$artifact_path" 2>&1 > ".new.$token.bin"); then
        kept_giveup "$(kept_why . "$err")"
    fi
    if [ "$(($(wc -c < ".new.$token.bin")))" -ne "$size" ] 2>/dev/null; then kept_giveup WRITE; fi
    chmod 700 ".new.$token.bin" 2>/dev/null
    # The reference goes in place only now, when the copy is whole, and just
    # before the copy: a reference that names a copy is never missing, and a
    # copy that is just stored is never without one. A failure takes it back.
    if ! kept_ref_place; then kept_giveup "$(kept_ref_reason)"; fi
    if ! mv -f -- ".new.$token.bin" "bin-$digest" 2>/dev/null; then
        rm -f -- "ref-$keep_ref"
        kept_giveup WRITE
    fi
    kept_prune
    kept_count
    kept_note stored "${prune_note:-$kept_replaced}" "$kept_ours" "$kept_others"
    exit 0
}
`

// posixKeptStart is the step before the artifact is asked for, when the option
// is on. A step that dies without a word is not kept: the default outcome is
// notstored, never off.
const posixKeptStart = `kept_expire=true
kept_out="$session/.kept"
kept_outcome=notstored
kept_reason=WRITE
kept_replaced=-
kept_ours=0
kept_others=0
kept_read() {
    if [ -f "$kept_out" ] && [ ! -L "$kept_out" ]; then
        IFS=' ' read -r kept_outcome kept_reason kept_ours kept_others < "$kept_out" || :
    fi
}
if [ "$(uname -s)" != Linux ]; then
    kept_reason=PLATFORM
else
    status=0
    ( kept_try ) || status=$?
    kept_read
    case "$status" in
        0) cache_hit=true ;;
        10) kept_replaced=$kept_reason; kept_outcome=pending ;;
        *) ;;
    esac
fi
`

// posixKeptStoreStep keeps a freshly uploaded and verified artifact.
const posixKeptStoreStep = `    if [ "$kept_outcome" = pending ]; then
        status=0
        ( kept_store ) || status=$?
        kept_read
        [ "$status" -eq 0 ] || [ "$kept_outcome" = notstored ] || { kept_outcome=notstored; kept_reason=WRITE; }
    fi
`

// posixKeptSay tells the client what the start did about a kept copy.
const posixKeptSay = `printf 'SB1 KEPT %s %s %s %s %s\n' "$token" "$kept_outcome" "$kept_reason" "$kept_ours" "$kept_others"
`

// posixKeptCheckBody lists the kept directory for the program. Its answer is
// one SB1K line per fact, from a fixed grammar, and nothing in the directory is
// changed.
const posixKeptCheckBody = `set -eu
umask 077
[ "$(uname -s)" = Linux ] || { printf 'SB1K DIR PLATFORM\nSB1K END\n'; exit 0; }
@TRUST@
@KEPT@
kept_create=false
kept_repair=false
kept_expire=false
if kept_enter; then
    printf 'SB1K DIR OK\n'
    for sha in $(kept_bins); do
        if [ -f "./bin-$sha" ] && [ ! -L "./bin-$sha" ]; then
            printf 'SB1K BIN %s %s\n' "$sha" "$(($(wc -c < "./bin-$sha")))"
        fi
    done
    live=$(kept_refs)
    refs=0
    for sha in $live; do
        case "$sha" in TRUNCATED|UNKNOWNREF) ;; *) refs=$((refs + 1)) ;; esac
    done
    printf 'SB1K REFS %s\n' "$refs"
    mine=-
    if kept_valid_id "$keep_ref" && [ -f "ref-$keep_ref" ] && [ ! -L "ref-$keep_ref" ]; then
        if [ "$(find "ref-$keep_ref" -prune -size -201c -print 2>/dev/null)" = "ref-$keep_ref" ]; then
            kept_ref_read "ref-$keep_ref"
            if [ "$mark" = SB_REF_V1 ] && kept_valid_sha "$sha"; then mine=$sha; fi
        fi
    fi
    printf 'SB1K MINE %s\n' "$mine"
else
    printf 'SB1K DIR %s\n' "$kept_fail"
fi
printf 'SB1K END\n'
`

// posixKeptRemoveBody removes this installation's reference and the copies
// that no reference names (scope own), or everything of the kept directory
// (scope all), after the same checks of owner, mode and marker. It never
// follows a symlink and never crosses a mount point: the directory is renamed
// out of the way first, so that a start that runs meanwhile makes a new one.
const posixKeptRemoveBody = `set -eu
umask 077
[ "$(uname -s)" = Linux ] || { printf 'SB1K DIR PLATFORM\nSB1K END\n'; exit 0; }
@TRUST@
@KEPT@
kept_create=false
kept_repair=true
kept_expire=true
if ! kept_enter; then
    printf 'SB1K DIR %s\nSB1K END\n' "$kept_fail"
    exit 0
fi
bins_before=$(kept_bins | wc -l)
own=no
left=0
case "$scope" in
    own)
        if kept_valid_id "$keep_ref" && [ -e "ref-$keep_ref" -o -L "ref-$keep_ref" ]; then
            own=yes
            kept_remove_entry "ref-$keep_ref"
            # A directory of that name is left alone and counted, not called removed.
            if [ -e "ref-$keep_ref" ] || [ -L "ref-$keep_ref" ]; then left=1; fi
        fi
        kept_prune
        # A copy that no reference names and that is still there could not be
        # removed (in use, mounted): it is counted, not called removed.
        stay=$(kept_refs)
        case "$stay" in
            *TRUNCATED*|*UNKNOWNREF*) ;;
            *)
                for sha in $(kept_bins); do
                    case "$stay" in *"$sha"*) continue ;; esac
                    left=$((left + 1))
                done ;;
        esac
        ;;
    all)
        # Files and symlinks only, by name, and never into a directory: a mount
        # point or a directory that is not ours is left and counted.
        find . ! -name . -prune ! -name .marker \( -type f -o -type l \) -exec rm -f -- {} + 2>/dev/null || :
        left=$(find . ! -name . -prune ! -name .marker -print 2>/dev/null | wc -l)
        ;;
esac
bins_after=$(kept_bins | wc -l)
if [ -z "$(find . ! -name . -prune ! -name .marker -print 2>/dev/null | head -n 1)" ]; then
    rm -f -- .marker
    cd /
    rmdir -- "$kept_dir" 2>/dev/null || :
fi
removed=$((bins_before - bins_after))
[ "$removed" -ge 0 ] || removed=0
printf 'SB1K OWN %s\nSB1K LEFT %s\nSB1K DONE %s\nSB1K END\n' "$own" "$left" "$removed"
`

// posixKeptScript is a script of this file with its trusted functions and the
// variable assignments that it expects, as one sh -c argument.
func posixKeptScript(assignments, body string) string {
	body = strings.ReplaceAll(body, "@TRUST@", posixTrustFunctions)
	body = strings.ReplaceAll(body, "@KEPT@", posixKeptFunctions)
	return assignments + body
}
