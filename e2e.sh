#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp" 2>/dev/null || true' EXIT

# build before overriding HOME so go's cache stays in the real one
go build -o "$tmp/tix" .

# isolated database so the suite never touches a real ~/.tix DB
export TIX_DB="$tmp/tix.db"
# the suite claims far more than the default cap of 3; the cap gets its own checks
export TIX_MAX_ACTIVE=0
# the update check would reach the network
export TIX_NO_UPDATE=1

pass=0
check() {
  local desc="$1" expected="$2"
  shift 2
  local out
  out=$("$@" 2>&1) || true
  if grep -qF -- "$expected" <<<"$out"; then
    echo "ok: $desc"
    pass=$((pass + 1))
  else
    echo "FAIL: $desc" >&2
    echo "  expected: $expected" >&2
    echo "  got:" >&2
    echo "$out" >&2
    exit 1
  fi
}

check_absent() {
  local desc="$1" unexpected="$2"
  shift 2
  local out
  out=$("$@" 2>&1) || true
  if grep -qF -- "$unexpected" <<<"$out"; then
    echo "FAIL: $desc" >&2
    echo "  unexpected: $unexpected" >&2
    echo "  got:" >&2
    echo "$out" >&2
    exit 1
  fi
  echo "ok: $desc"
  pass=$((pass + 1))
}

check_status() {
  local desc="$1" status="$2"
  shift 2
  set +e
  "$@" >/dev/null 2>&1
  local got=$?
  set -e
  if [[ "$got" -eq "$status" ]]; then
    echo "ok: $desc"
    pass=$((pass + 1))
  else
    echo "FAIL: $desc" >&2
    echo "  expected status: $status" >&2
    echo "  got status: $got" >&2
    exit 1
  fi
}

# ids are random UUIDs, so a ticket is tracked by the UUID captured when it is
# added, and expected output is built from its current short ref: a short ref
# grows when a newer ticket starts with the same hex, so one captured early
# can stop matching later output
uuid_of() { "$tmp/tix" show "$1" --json --compact --fields id | sed -E 's/^\{"id":"([^"]+)"\}$/\1/'; }
ref() { "$tmp/tix" show "$1" | awk 'NR==1 {print $1}'; }
hex() { local r; r=$(ref "$1"); echo "${r#*-}"; }

# add_ticket VAR DESC EXPECTED ARGS...: checks `tix add ARGS` like check does,
# then stores the new ticket's UUID in VAR
add_ticket() {
  local var="$1" desc="$2" expected="$3"
  shift 3
  local out
  out=$("$tmp/tix" add "$@" 2>&1) || true
  if ! grep -qF -- "$expected" <<<"$out"; then
    echo "FAIL: $desc" >&2
    echo "  expected: $expected" >&2
    echo "  got:" >&2
    echo "$out" >&2
    exit 1
  fi
  echo "ok: $desc"
  pass=$((pass + 1))
  printf -v "$var" '%s' "$(uuid_of "$(grep -oE '^[a-z0-9]+-[0-9a-f]{4,}' <<<"$out" | tail -1)")"
}

# releases stamp main.version through ldflags; other builds report their module or VCS version
check "--version reports the build" "tix version " "$tmp/tix" --version

# help, version, and completion never open the database, so they keep working
# when the database path cannot be created
: >"$tmp/not-a-dir"
unusable_db="$tmp/not-a-dir/tix.db"
check_status "--help works without a usable database" 0 env TIX_DB="$unusable_db" "$tmp/tix" --help
check_status "--version works without a usable database" 0 env TIX_DB="$unusable_db" "$tmp/tix" --version
check_status "completion works without a usable database" 0 env TIX_DB="$unusable_db" "$tmp/tix" completion bash
check_status "help subcommand works without a usable database" 0 env TIX_DB="$unusable_db" "$tmp/tix" help list
check "a ticket command reports the unusable database" "mkdir failed" env TIX_DB="$unusable_db" "$tmp/tix" list --project acme
check_status "a ticket command fails on the unusable database" 1 env TIX_DB="$unusable_db" "$tmp/tix" list --project acme

# projects are rows: a name has to be created before tickets can land in it,
# either up front or with --create on the first ticket
add_ticket login "add --create defines project acme" "created project acme" --project acme "fix login bug" -b "users can't log in" --create
add_ticket docs "add high-priority ticket" "[P0] write docs" --project acme "write docs" -b "README" -p 0
check "add prints the project prefix" "ac-" ref "$docs"
check "add stores a UUIDv4 id" "ok" bash -c "grep -qE '^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$' <<<'$docs' && echo ok"
add_ticket parser "add ticket in a second project" "[P2] refactor parser" --project zen "refactor parser" -b "split tokens" --create
check "the second project's ticket has its prefix" "ze-" ref "$parser"
printf "generated body from a file" >"$tmp/body.txt"
add_ticket filed "add reads body from file" "[P1] file-backed ticket" --project files "file-backed ticket" --body-file "$tmp/body.txt" -p 1 --create
printf '## Problem\n\nrestore probe via file\n\n## Scope\n\nuse `templates/layout.html`\n' >"$tmp/edit-body.md"
check "edit reads body from file" "restore probe via file" "$tmp/tix" edit "$filed" --body-file "$tmp/edit-body.md" --json

# an unknown project is the error that stops a typo from forking the backlog
check "add rejects an unknown project" 'unknown project "acmee"' "$tmp/tix" add --project acmee "typo ticket" -b body
check "unknown project error lists known ones" "known projects are acme, files, zen" "$tmp/tix" add --project acmee "typo ticket" -b body
check_status "add with an unknown project exits non-zero" 1 "$tmp/tix" add --project acmee "typo ticket" -b body
check "add rejects an oversized estimate with rule, observed, limit" "estimate: 900, max 500 [estimate-over-limit]" "$tmp/tix" add --project acme "too big" -b "$(printf '## Estimate\n900 lines.\n')"
check_status "add rejecting an oversized ticket exits non-zero" 1 "$tmp/tix" add --project acme "too big" -b "$(printf '## Estimate\n900 lines.\n')"
check "add --json reports the violation as JSON" '"rule":"estimate-over-limit"' "$tmp/tix" add --project acme "too big" --json -b "$(printf '## Estimate\n900 lines.\n')"
check "list rejects an unknown project" 'unknown project "acmee"' "$tmp/tix" list --project acmee
check_status "list with an unknown project exits non-zero" 1 "$tmp/tix" list --project acmee

# variant spellings resolve to the project that exists instead of making a new
# one, which is what agents with no shell history keep producing
check "a variant spelling lists the real project" "fix login bug" "$tmp/tix" list --project ACME
check "a punctuated variant resolves too" "fix login bug" "$tmp/tix" list --project a-c-m-e
# 'acme!' sorts after 'acme', so a prefix derived from the typed name instead of
# the resolved one would print acm- for a ticket that is really ac-
add_ticket variant "--create on an existing variant reuses it" "[P2] variant ticket" --project 'acme!' "variant ticket" -b body --create
check "the variant ticket prints the resolved prefix" "ac-" ref "$variant"
check_absent "the variant did not create a second project" "Acme (" "$tmp/tix" projects
variant_ref=$(ref "$variant")
check "rm removes the variant ticket" "$variant_ref removed" "$tmp/tix" rm "$variant" --project acme

check "list shows all acme tickets" "write docs" "$tmp/tix" list --project acme
check "list acme also shows #1" "fix login bug" "$tmp/tix" list --project acme
check_absent "list acme excludes zen ticket" "refactor parser" "$tmp/tix" list --project acme
check "list supports JSON output" '"title": "write docs"' "$tmp/tix" list --project acme --json
check "list supports compact JSON output" "[{\"id\":\"$docs\"," "$tmp/tix" list --project acme --json --compact
check "list filters by status" '"status":"open"' "$tmp/tix" list --project acme --status open --json --compact
check "list filters by priority" '"priority":0' "$tmp/tix" list --project acme --priority 0 --json --compact
check "list limits results" "[{\"id\":\"$docs\"," "$tmp/tix" list --project acme --limit 1 --json --compact
check "list supports JSON field selection" "[{\"id\":\"$docs\",\"title\":\"write docs\"}" "$tmp/tix" list --project acme --limit 1 --json --compact --fields id,title
check "list exposes order when requested" "[{\"id\":\"$docs\",\"order\":2}" "$tmp/tix" list --project acme --limit 1 --json --compact --fields id,order
check "list exposes concepts when requested" "[{\"concepts\":[],\"id\":\"$docs\"}" "$tmp/tix" list --project acme --limit 1 --json --compact --fields id,concepts
check "list filters by concept" '[]' "$tmp/tix" list --project acme --concept auth.session --json --compact

# search is the duplicate check: it looks in the body as well as the title, so
# a ticket whose subject only appears in its description still turns up
check "search matches a title" "fix login bug" "$tmp/tix" search --project acme login
check "search matches a body" "write docs" "$tmp/tix" search --project acme README
check "search ignores case" "fix login bug" "$tmp/tix" search --project acme LOGIN
check "search joins unquoted words into one term" "fix login bug" "$tmp/tix" search --project acme fix login
check_absent "search stays inside the project" "refactor parser" "$tmp/tix" search --project acme parser
check_absent "search treats wildcards literally" "write docs" "$tmp/tix" search --project acme '%'
check "search supports JSON field selection" "[{\"id\":\"$docs\",\"title\":\"write docs\"}" "$tmp/tix" search --project acme docs --json --compact --fields id,title
check "search requires a term" "search term is required" "$tmp/tix" search --project acme
check_status "search without a term exits non-zero" 1 "$tmp/tix" search --project acme
check "search rejects an unknown project" 'unknown project "acmee"' "$tmp/tix" search --project acmee login

check "projects lists acme counts" "acme (ac) open=2 total=2" "$tmp/tix" projects
check "projects lists files counts" "files (fi) open=1 total=1" "$tmp/tix" projects
check "projects lists zen counts" "zen (ze) open=1 total=1" "$tmp/tix" projects
check "projects supports JSON output" '"status_counts": {' "$tmp/tix" projects --json
check "projects supports compact JSON output" '[{"project":"acme",' "$tmp/tix" projects --json --compact
check "projects supports JSON field selection" '[{"project":"acme","total":2}' "$tmp/tix" projects --json --compact --fields project,total

# projects can also be created up front, with the ID prefix and repo path the
# rest of tix reads back
check "projects add creates a project" "created project sandbox (sbx)" "$tmp/tix" projects add sandbox --key sbx --repo-path /tmp/sandbox
check "projects lists a project with no tickets" "sandbox (sbx)" "$tmp/tix" projects
check "projects reports the repo path in JSON" '"repo_path":"/tmp/sandbox"' "$tmp/tix" projects --json --compact
check "projects add rejects a duplicate" 'project "sandbox" already exists' "$tmp/tix" projects add sandbox
check "projects add rejects a variant of an existing project" 'already exists as "sandbox"' "$tmp/tix" projects add Sand-Box
check_status "projects add with a duplicate exits non-zero" 1 "$tmp/tix" projects add SANDBOX
check_status "listing an empty project succeeds" 0 "$tmp/tix" list --project sandbox
add_ticket sandboxed "add to a project with a pinned key" "[P2] sandbox ticket" --project sandbox "sandbox ticket" -b body
check "a pinned key prefixes the project's ticket ids" "sbx-" ref "$sandboxed"
check "best-practices shows agent loop" "claim-next --project NAME ->" "$tmp/tix" best-practices
check "best-practices steers agents to plain text" "Output: plain text is the default" "$tmp/tix" best-practices
check "agent-guide alias works" "Use: TIX_DB=.tix/tix.db tix" "$tmp/tix" agent-guide
check "best-practices supports compact JSON" '{"use":"TIX_DB=.tix/tix.db tix",' "$tmp/tix" best-practices --json --compact
check "best-practices supports JSON field selection" '{"use":"TIX_DB=.tix/tix.db tix"}' "$tmp/tix" best-practices --json --compact --fields use
pushd "$tmp" >/dev/null
printf "# Existing\n" > AGENTS.md
init_out=$("$tmp/tix" init-agent acme)
if grep -qF "updated $tmp/AGENTS.md" <<<"$init_out" && grep -qF "created $tmp/CLAUDE.md" <<<"$init_out"; then
  echo "ok: init-agent updates AGENTS and creates CLAUDE"
  pass=$((pass + 1))
else
  echo "FAIL: init-agent updates AGENTS and creates CLAUDE" >&2
  echo "$init_out" >&2
  exit 1
fi
check "init-agent is idempotent" "unchanged $tmp/AGENTS.md" "$tmp/tix" init-agent acme
for pair in "tix claim-next --project acme\`:AGENTS.md" "# Existing:AGENTS.md" "TIX_DB=.tix/tix.db tix:CLAUDE.md"; do
  needle="${pair%%:*}"
  file="${pair##*:}"
  if grep -qF -- "$needle" "$file"; then
    echo "ok: $file contains '$needle'"
    pass=$((pass + 1))
  else
    echo "FAIL: $file missing '$needle'" >&2
    echo "  --- $file contents ---" >&2
    cat "$file" >&2
    exit 1
  fi
done
popd >/dev/null

mkdir -p "$tmp/git-project/nested"
git -C "$tmp/git-project" init -q
pushd "$tmp/git-project/nested" >/dev/null
check "init-agent finds Git repository root" "/git-project/AGENTS.md" "$tmp/tix" init-agent acme
if [[ -f "$tmp/git-project/CLAUDE.md" && ! -f "$tmp/git-project/nested/CLAUDE.md" ]]; then
  echo "ok: init-agent writes guidance at Git root"
  pass=$((pass + 1))
else
  echo "FAIL: init-agent writes guidance at Git root" >&2
  exit 1
fi
popd >/dev/null

# a repo that checks in .tix/config.json keeps its tickets to itself, with no
# TIX_DB in the environment — HOME moves too, so a wrong answer lands in a
# throwaway global database instead of the real ~/.tix one
repo_home="$tmp/repo-home"
mkdir -p "$repo_home" "$tmp/own-backlog/.tix" "$tmp/own-backlog/cmd"
printf '{"db": "tix.db"}\n' > "$tmp/own-backlog/.tix/config.json"
solo() { env -u TIX_DB HOME="$repo_home" "$tmp/tix" "$@"; }
pushd "$tmp/own-backlog/cmd" >/dev/null
check "repo config creates the project in the repo's own database" "created project own" solo projects add own
check "repo config files the ticket in the repo's own database" "own ticket" solo add --project own "own ticket" -b "lives in the repo"
check "repo config is found from a subdirectory" "own ticket" solo list --project own
popd >/dev/null
if [[ -f "$tmp/own-backlog/.tix/tix.db" && ! -e "$repo_home/.tix" ]]; then
  echo "ok: the repo's tickets never reach the global database"
  pass=$((pass + 1))
else
  echo "FAIL: the repo's tickets never reach the global database" >&2
  exit 1
fi

# the shape a hosted backend would arrive in: a config this tix cannot honor is
# an error, not a quiet fall back to the global backlog
mkdir -p "$tmp/hosted/.tix"
printf '{"remote": "https://tix.example.com/acme"}\n' > "$tmp/hosted/.tix/config.json"
pushd "$tmp/hosted" >/dev/null
check "a repo config naming no database fails loudly" 'sets no "db"' solo projects
check_status "a repo config naming no database exits non-zero" 1 solo projects
popd >/dev/null

check "next returns highest priority first" "write docs" "$tmp/tix" next --project acme
check "next supports JSON output" "\"id\": \"$docs\"" "$tmp/tix" next --project acme --json
check "next supports compact JSON output" "{\"id\":\"$docs\"," "$tmp/tix" next --project acme --json --compact
check "next supports JSON field selection" "{\"id\":\"$docs\",\"title\":\"write docs\"}" "$tmp/tix" next --project acme --json --compact --fields id,title
check "show displays full ticket details" "README" "$tmp/tix" show "$docs"
check "show supports compact JSON output" "{\"id\":\"$docs\"," "$tmp/tix" show "$docs" --json --compact
check "show supports JSON field selection" "{\"id\":\"$docs\",\"status\":\"open\"}" "$tmp/tix" show "$docs" --json --compact --fields id,status
check_absent "show hides order by default" '"order"' "$tmp/tix" show "$docs" --json --compact
check "show exposes order when requested" "{\"id\":\"$docs\",\"order\":2}" "$tmp/tix" show "$docs" --json --compact --fields id,order
check "claim-next marks ticket in progress" '"status":"in_progress"' "$tmp/tix" claim-next --project zen --json --compact
check "claim-next removes claimed ticket from next" "no open tickets" "$tmp/tix" next --project zen

# claim-next stops at the human's review capacity instead of growing a queue
"$tmp/tix" add --project capped "first" -b "one" --create >/dev/null
"$tmp/tix" add --project capped "second" -b "two" >/dev/null
check "set-max-active caps a project" "capped max active 1" "$tmp/tix" projects set-max-active capped 1
check_status "claim-next claims under the project cap" 0 "$tmp/tix" claim-next --project capped
check_status "claim-next exits 4 at the project cap" 4 "$tmp/tix" claim-next --project capped
check "claim-next lists what is waiting on review" "first" "$tmp/tix" claim-next --project capped
check "set-max-active 0 removes the project cap" "capped max active 0" "$tmp/tix" projects set-max-active capped 0
check_status "claim-next exits 4 at the global cap" 4 env TIX_MAX_ACTIVE=1 "$tmp/tix" claim-next --project capped

# a ticket claimed by an agent that died stays in_progress forever, so stale is
# the only thing that names it again. --for 0 stands in for waiting a day.
check "stale finds a claimed ticket once the window is zero" "$(ref "$parser")" "$tmp/tix" stale --project zen --for 0
check "stale reports how long a ticket has been idle" "idle" "$tmp/tix" stale --project zen --for 0
check_absent "stale ignores a ticket claimed just now" "$(ref "$parser")" "$tmp/tix" stale --project zen
check_absent "stale ignores tickets nobody claimed" "ac-" "$tmp/tix" stale --project acme --for 0
check "stale can look at another status" "ac-" "$tmp/tix" stale --project acme --for 0 --status open
check "stale supports JSON field selection" "[{\"id\":\"$parser\",\"status\":\"in_progress\"}]" "$tmp/tix" stale --project zen --for 0 --json --compact --fields id,status
check "stale rejects a negative window" "--for must be >= 0" "$tmp/tix" stale --project zen --for -1h
check_status "stale with a negative window exits non-zero" 1 "$tmp/tix" stale --project zen --for -1h

# timestamps are stored, so show surfaces them rather than leaving the database
# the only place they exist
check "show reports when a ticket was created" "created 20" "$tmp/tix" show "$docs"
check "show reports the last write" "updated 20" "$tmp/tix" show "$docs"
check "show keeps timestamps in JSON" '"updated_at":' "$tmp/tix" show "$docs" --json --compact
check "bump login to priority 0" "$(ref "$login") -> P0" "$tmp/tix" bump "$login" 0
check "next now returns bumped ticket" "fix login bug" "$tmp/tix" next --project acme

# a ticket resolves by its prefixed short ref, its bare hex, or its full UUID;
# the prefixed form additionally checks the project
check "show accepts a prefixed id" "$(ref "$login") [P0] fix login bug" "$tmp/tix" show "$(ref "$login")"
check "show accepts a bare hex id" "$(ref "$login") [P0] fix login bug" "$tmp/tix" show "$(hex "$login")"
check "show accepts a full UUID" "$(ref "$login") [P0] fix login bug" "$tmp/tix" show "$login"
check "show emits a string id in JSON" "{\"id\":\"$login\"," "$tmp/tix" show "$(ref "$login")" --json --compact
check "prefixed id from the wrong project is rejected" 'belongs to project "acme"' "$tmp/tix" show "ze-$(hex "$login")"
check_status "wrong-project id exits non-zero" 1 "$tmp/tix" show "ze-$(hex "$login")"
check "prefix lists derived prefixes" "acme ac" "$tmp/tix" prefix
check "prefix reports one project" "zen ze" "$tmp/tix" prefix zen

# a bare id names no project, so mutations say which backlog they touched and
# an explicit --project must agree with the ticket instead of being ignored
check "show accepts a matching --project" "fix login bug" "$tmp/tix" show "$login" --project acme
check "show rejects a mismatched --project" 'belongs to project "acme"' "$tmp/tix" show "$login" --project zen
check_status "mismatched --project exits non-zero" 1 "$tmp/tix" show "$login" --project zen
check "a variant spelling still matches" "fix login bug" "$tmp/tix" show "$login" --project ACME
check "mismatched --project rejects an unknown project" 'unknown project "acmee"' "$tmp/tix" show "$login" --project acmee
check "bump names the project it touched" "$(ref "$login") -> P0 (acme: fix login bug)" "$tmp/tix" bump "$login" 0 --project acme
check_status "bump rejects a mismatched --project" 1 "$tmp/tix" bump "$login" 3 --project zen
check "bump left the priority alone after rejecting" "$(ref "$login") [P0]" "$tmp/tix" show "$login"
check_status "done rejects a mismatched --project" 1 "$tmp/tix" done "$login" --project zen
check_absent "done left the ticket open after rejecting" "x $(ref "$login")" "$tmp/tix" list --project acme -a

# edit's --project moves a ticket rather than scoping the lookup, so the move
# itself has to show up in the confirmation
movable=$(uuid_of "$("$tmp/tix" add --project acme "movable ticket" -b body | awk '{print $1}')")
check "edit reports a cross-project move" "moved from acme to zen" "$tmp/tix" edit "$movable" --project zen
check "the moved ticket lists under zen" "movable ticket" "$tmp/tix" list --project zen
check_absent "edit stays quiet when the project is unchanged" "moved from" "$tmp/tix" edit "$movable" --title "renamed ticket"
"$tmp/tix" rm "$movable" --project zen >/dev/null

docs_ref=$(ref "$docs")
check "rm removes a ticket" "$docs_ref removed (acme: write docs)" "$tmp/tix" rm "$docs" --project acme
# done runs ~/.tix/done-hook, so isolate HOME from the user's real one
mkdir -p "$tmp/home/.tix"
printf '#!/bin/sh\necho "{\\"stage\\":\\"test\\"}"\nexit 1\n' >"$tmp/home/.tix/done-hook"
chmod +x "$tmp/home/.tix/done-hook"
check_status "done refuses when the done hook fails" 1 env HOME="$tmp/home" "$tmp/tix" done "$login"
check "the failed attempt records its stage" '"result":"fail","stage":"test"' "$tmp/tix" show "$login" --events --json --compact
rm "$tmp/home/.tix/done-hook"
capped=$("$tmp/tix" add "over the cap" -b body --project acme --json --compact | sed 's/.*"id":"\([^"]*\)".*/\1/')
check_status "claim stops at the cap" 4 env TIX_MAX_ACTIVE=1 "$tmp/tix" claim "$capped"
check "claim --over-cap claims past it and says there is no base" "no base commit recorded" env TIX_MAX_ACTIVE=1 "$tmp/tix" claim "$capped" --over-cap
check "claim --over-cap records a claim event" '"event":"claim"' "$tmp/tix" show "$capped" --events --json --compact
"$tmp/tix" rm "$capped" --project acme >/dev/null
check "done marks a ticket" "$(ref "$login") done (acme: fix login bug)" env HOME="$tmp/home" "$tmp/tix" done "$login"
check_absent "list excludes done ticket" "$(ref "$login")" "$tmp/tix" list --project acme
check "list --all shows done ticket" "x $(ref "$login")" "$tmp/tix" list --project acme -a
check "show --events prints the done transition" " done" "$tmp/tix" show "$login" --events
check "show --events supports JSON" '"event":"done"' "$tmp/tix" show "$login" --events --json --compact
check_status "reject requires a reason" 1 "$tmp/tix" reject "$login"
check "reject sends done work back" "rejected $login" "$tmp/tix" reject "$login" --reason "missed a case"
check "reject records its reason" '"from":"done","reason":"missed a case"' "$tmp/tix" show "$login" --events --json --compact
check "done closes the rejected ticket again" "$(ref "$login") done" env HOME="$tmp/home" "$tmp/tix" done "$login"
check "reopen returns a done ticket to open" "reopened $login" "$tmp/tix" reopen "$login" --reason "broke later"
check "reopen records its reason" '"event":"reopen","at":' "$tmp/tix" show "$login" --events --json --compact
check "done closes the reopened ticket" "$(ref "$login") done" env HOME="$tmp/home" "$tmp/tix" done "$login"
check "events lists a reject reason" "missed a case" "$tmp/tix" events --project acme --kind reject --since 30d
check_absent "events --kind reject omits reopens" "broke later" "$tmp/tix" events --project acme --kind reject
check "events --kind reopen lists reopens" "broke later" "$tmp/tix" events --project acme --kind reopen --json --compact
check_absent "events leaves other projects out" "$(ref "$login")" "$tmp/tix" events --project zen --kind reject
check_status "events rejects an unknown kind" 1 "$tmp/tix" events --project acme --kind rejct
check "events names the valid kinds" "valid kinds are" "$tmp/tix" events --project acme --kind rejct
check "note appends a handoff note" "noted $login" "$tmp/tix" note "$login" "stopped at docs; next: e2e"
printf 'decided by brian: keep it\n' > "$tmp/note.md"
check "note reads --body-file" "noted $login" "$tmp/tix" note "$login" --body-file "$tmp/note.md"
check "show prints notes" "stopped at docs; next: e2e" "$tmp/tix" show "$login"
check "show prints file notes" "decided by brian: keep it" "$tmp/tix" show "$login"
check_status "note rejects an empty note" 1 "$tmp/tix" note "$login"
check_status "note rejects text and --body-file together" 1 "$tmp/tix" note "$login" x --body-file "$tmp/note.md"
check_status "note rejects a mismatched --project" 1 "$tmp/tix" note "$login" "nope" --project zen
check_absent "mismatched note records nothing" "nope" "$tmp/tix" show "$login"
# work that already shipped is still a duplicate, so search sees closed tickets
# without being asked
check "search finds a done ticket" "x $(ref "$login")" "$tmp/tix" search --project acme login
check_absent "search narrows to a status on request" "$(ref "$login")" "$tmp/tix" search --project acme login --status open
check "projects counts done tickets" "acme (ac) done=1 total=1" "$tmp/tix" projects
check "next has no open tickets left" "no open tickets" "$tmp/tix" next --project acme

check "claimed ticket appears with all tickets" "refactor parser" "$tmp/tix" list --project zen --all

# concurrency: parallel agents share one database file, so every process must
# get through instead of failing with SQLITE_BUSY, and no ticket may be claimed
# twice
parallel=8
"$tmp/tix" projects add par >/dev/null
for i in $(seq 1 "$parallel"); do
  "$tmp/tix" add --project par "parallel ticket $i" --body "body $i" >/dev/null
done

for i in $(seq 1 "$parallel"); do
  "$tmp/tix" claim-next --project par --json --compact --fields id >"$tmp/claim.$i.out" 2>&1 &
done
wait

claimed=$(cat "$tmp"/claim.*.out)
distinct=$(sort -u <<<"$claimed" | grep -c '^{"id":"[0-9a-f-]*"}$' || true)
if [[ "$distinct" -eq "$parallel" ]]; then
  echo "ok: $parallel parallel claims each returned a distinct ticket"
  pass=$((pass + 1))
else
  echo "FAIL: $parallel parallel claims each returned a distinct ticket" >&2
  echo "  distinct successful claims: $distinct" >&2
  echo "  got:" >&2
  echo "$claimed" >&2
  exit 1
fi

for i in $(seq 1 "$parallel"); do
  "$tmp/tix" add --project par "parallel add $i" --body "body" >"$tmp/add.$i.out" 2>&1 &
done
wait

# parallel agents all passing --create race to create the same project; exactly
# one may win, and none may fail
for i in $(seq 1 "$parallel"); do
  "$tmp/tix" add --project racer "racing add $i" --body "body" --create >"$tmp/race.$i.out" 2>&1 &
done
wait

raced=$(cat "$tmp"/race.*.out)
raced_ok=$(grep -c '^ra-[0-9a-f]* ' <<<"$raced" || true)
raced_created=$(grep -c '^created project racer$' <<<"$raced" || true)
if [[ "$raced_ok" -eq "$parallel" && "$raced_created" -eq 1 ]]; then
  echo "ok: $parallel parallel --create adds made one project and $parallel tickets"
  pass=$((pass + 1))
else
  echo "FAIL: $parallel parallel --create adds made one project and $parallel tickets" >&2
  echo "  successful adds: $raced_ok (want $parallel), projects created: $raced_created (want 1)" >&2
  echo "$raced" >&2
  exit 1
fi
check "the race created exactly one project" "racer (ra) open=8 total=8" "$tmp/tix" projects

added=$(cat "$tmp"/add.*.out)
added_ok=$(grep -c '^pa-[0-9a-f]* ' <<<"$added" || true)
if [[ "$added_ok" -eq "$parallel" ]]; then
  echo "ok: $parallel parallel adds all succeeded"
  pass=$((pass + 1))
else
  echo "FAIL: $parallel parallel adds all succeeded" >&2
  echo "  successful adds: $added_ok" >&2
  echo "  got:" >&2
  echo "$added" >&2
  exit 1
fi

check_absent "parallel commands never report a locked database" "database is locked" cat "$tmp"/claim.*.out "$tmp"/add.*.out

# mcp: the server ships on the tix binary itself, so a release install can run it
check "mcp subcommand is registered" "Run an MCP server" "$tmp/tix" --help

mcp_in="$tmp/mcp.in"
mcp_out="$tmp/mcp.out"
mkfifo "$mcp_in"
: >"$mcp_out"
{
  printf '%s\n' \
    '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"e2e","version":"1"}}}' \
    '{"jsonrpc":"2.0","method":"notifications/initialized"}' \
    '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
  # hold the pipe open until the reply lands; on EOF the server shuts down
  # without answering
  for _ in $(seq 1 50); do
    grep -qF '"tix_projects"' "$mcp_out" && break
    sleep 0.1
  done
} >"$mcp_in" &
"$tmp/tix" mcp <"$mcp_in" >"$mcp_out" 2>&1
wait

check "mcp answers initialize over stdio" '"serverInfo":{"name":"tix"' cat "$mcp_out"
# the version comes off the binary, the same one --version reports
# rather than a number written into the server that release tags would outrun
check "mcp reports the binary's version" "\"version\":\"$("$tmp/tix" --version | sed 's/^tix version //')\"" cat "$mcp_out"
check "mcp advertises ticket tools" '"name":"tix_projects"' cat "$mcp_out"

# the MCP surface is the authoring set only; claiming and closing stay on the
# CLI so a client cannot close tickets it never worked on
for cut in tix_claim_next tix_done tix_rm tix_next tix_bump tix_project_add; do
  check_absent "mcp does not advertise $cut" "\"name\":\"$cut\"" cat "$mcp_out"
done

# a recorded repo path makes --project unnecessary inside that checkout, which
# is the common case now that one database holds every repo's backlog
repo="$tmp/repo"
mkdir -p "$repo/internal/deep"
check "projects add records a repo path" "created project inferred (inf)" "$tmp/tix" projects add inferred --key inf --repo-path "$repo"
check "add infers the project from the working directory" "[P2] inferred ticket" bash -c "cd '$repo/internal/deep' && '$tmp/tix' add 'inferred ticket' -b body"
check "the inferred ticket landed in the registered project" "inf-" bash -c "cd '$repo' && '$tmp/tix' list"
check "next infers the project too" "inferred ticket" bash -c "cd '$repo/internal/deep' && '$tmp/tix' next"
check "claim-next infers the project too" '"project":"inferred"' bash -c "cd '$repo' && '$tmp/tix' claim-next --json --compact"
check "an explicit --project overrides the directory" "sandbox ticket" bash -c "cd '$repo' && '$tmp/tix' list --project sandbox"
check "set-repo-path registers a project created earlier" "zen $tmp/zen-repo" bash -c "mkdir -p '$tmp/zen-repo' && '$tmp/tix' projects set-repo-path zen '$tmp/zen-repo'"
check "a project registered later infers too" "refactor parser" bash -c "cd '$tmp/zen-repo' && '$tmp/tix' list --all"

# audit: done records HEAD, and a later revert of the ticket's commit (made
# after done, the usual order) lands as a reverted event exactly once
rv="$tmp/revert-repo"
rvgit() { git -C "$rv" -c user.email=t@example.com -c user.name=t "$@"; }
mkdir -p "$rv"
rvgit init -q -b main
rvgit commit -q --allow-empty -m base
"$tmp/tix" projects add reverty --key rv --repo-path "$rv" >/dev/null
add_ticket rv_id "add a ticket to revert" "[P2] revert me" --project reverty "revert me" -b body
echo x > "$rv/f"
check "done refuses a changed ticket with no plan" "has no indexed plan" env HOME="$tmp/home" "$tmp/tix" done "$rv_id"
mkdir -p "$rv/plans"
printf -- '---\nticket: %s\npaths: ["f"]\n---\n' "$(ref "$rv_id")" >"$rv/plans/$(ref "$rv_id").md"
env HOME="$tmp/home" "$tmp/tix" plan "$rv_id" >/dev/null
check "done records the repo's HEAD" "$(ref "$rv_id") done" env HOME="$tmp/home" "$tmp/tix" done "$rv_id"
check "done event carries the sha" '"branch":"main","dirty":true' "$tmp/tix" show "$rv_id" --events --json --compact
rvgit add f && rvgit commit -q -m "ticket work"
rvgit revert --no-edit HEAD >/dev/null
check "audit records the revert" "$(ref "$rv_id") reverted" "$tmp/tix" audit --project reverty
check_absent "audit is idempotent" "reverted" "$tmp/tix" audit --project reverty
check "audit rejects a non-positive window" "days must be > 0" "$tmp/tix" audit --project reverty --days 0

# stats folds the events the steps above recorded into workflow outcomes
check "stats reports the revert" "1 (100%)" "$tmp/tix" stats --project reverty
check "stats by week adds the review queue" "QUEUE" "$tmp/tix" stats --project reverty --by week
check "stats emits JSON" '"total"' "$tmp/tix" stats --project reverty --json
check "stats rejects an unknown grouping" "unknown --by" "$tmp/tix" stats --by month
check "stats rejects a bad window" "invalid --since" "$tmp/tix" stats --since soon

# claim takes a named ticket through the same guard, event, and caps as claim-next
"$tmp/tix" projects add claimy --key cly >/dev/null
claim_id() { "$tmp/tix" add --project claimy "$1" -b body --json --compact --fields id | sed -E 's/^\{"id":"([^"]+)"\}$/\1/'; }
claim_first=$(claim_id "first claim")
claim_second=$(claim_id "second claim")
claim_third=$(claim_id "third claim")
check "claim takes a prefixed id" '"status":"in_progress"' "$tmp/tix" claim "$(ref "$claim_first")" --json --compact
check "claim names the status it refuses" "is in_progress" "$tmp/tix" claim "$claim_first"
check_status "claim refuses a claimed ticket" 1 "$tmp/tix" claim "$claim_first"
check_status "claim rejects a mismatched --project" 1 "$tmp/tix" claim "$claim_second" --project zen
check_status "claim rejects an unknown ticket" 1 "$tmp/tix" claim 99
check_status "claim exits 4 at capacity" 4 env TIX_MAX_ACTIVE=1 "$tmp/tix" claim "$claim_second"
check "claim lists what is waiting on review" "first claim" env TIX_MAX_ACTIVE=1 "$tmp/tix" claim "$claim_second"
check "claim at capacity leaves the ticket open" '"status":"open"' "$tmp/tix" show "$claim_second" --json --compact --fields status
check "claim takes a bare hex id and prints the ticket" "$(ref "$claim_second") [P2] second claim" "$tmp/tix" claim "$(hex "$claim_second")"
check "claim supports JSON field selection" "{\"id\":\"$claim_third\"}" "$tmp/tix" claim "$claim_third" --json --compact --fields id
mkdir -p "$tmp/claim-home"
HOME="$tmp/claim-home" "$tmp/tix" done "$claim_first" >/dev/null
check "stats counts cycle time for a claimed ticket" '"cycle_p50_hours"' "$tmp/tix" stats --project claimy --json --compact

# close --no-change verifies the tree; gates required refuses a project with no hooks
nc="$tmp/nochange-repo"
mkdir -p "$nc" "$tmp/nochange-home"
git -C "$nc" init -q -b main
git -C "$nc" -c user.email=t@example.com -c user.name=t commit -q --allow-empty -m base
"$tmp/tix" projects add nochange --key nc --repo-path "$nc" >/dev/null
nc_id=$("$tmp/tix" add --project nochange "decide something" -b body --json --compact --fields id | sed -E 's/^\{"id":"([^"]+)"\}$/\1/')
"$tmp/tix" claim "$nc_id" >/dev/null
check "edit refuses to set done" "edit cannot set status done" "$tmp/tix" edit "$nc_id" --status done
check "close needs --no-change" "close needs --no-change" "$tmp/tix" close "$nc_id"
check "override needs a reason" "override needs --reason" "$tmp/tix" override "$nc_id"
check "override refuses a piped secret" "cannot be piped" sh -c 'echo secret | "$1" override "$2" --reason why' sh "$tmp/tix" "$nc_id"
check "override has no --force" "unknown flag: --force" "$tmp/tix" override "$nc_id" --reason why --force
echo x >"$nc/dirty"
check "close --no-change refuses a dirty tree" "untracked dirty" env HOME="$tmp/nochange-home" "$tmp/tix" close "$nc_id" --no-change
rm "$nc/dirty"
check "set-gates requires gates" "nochange gates required" "$tmp/tix" projects set-gates nochange required
check "done names a missing hook" "has no plan-hook" env HOME="$tmp/nochange-home" "$tmp/tix" done "$nc_id"
check "close --no-change closes an unchanged ticket" "$(ref "$nc_id") done" env HOME="$tmp/nochange-home" "$tmp/tix" close "$nc_id" --no-change

# web: the dashboard is the one view that needs every project at once, and its
# page is a template the compiler cannot check, so serve it for real and look
web_port=$((20000 + RANDOM % 20000))
HOME="$tmp/web-home" "$tmp/tix" web --port "$web_port" >"$tmp/web.log" 2>&1 &
web_pid=$!
trap 'kill "$web_pid" 2>/dev/null || true; rm -rf "$tmp" 2>/dev/null || true' EXIT

web_up=""
for _ in $(seq 1 50); do
  if curl -fsS "http://localhost:$web_port/" >"$tmp/web.html" 2>/dev/null; then
    web_up=yes
    break
  fi
  sleep 0.1
done
if [[ -z "$web_up" ]]; then
  echo "FAIL: web server never came up on port $web_port" >&2
  cat "$tmp/web.log" >&2
  exit 1
fi

check "web serves a page" "<title>tix" cat "$tmp/web.html"
check "web shows tickets from one project" "refactor parser" cat "$tmp/web.html"
check "web shows tickets from another project in the same page" "sandbox ticket" cat "$tmp/web.html"
check "web displays prefixed ticket ids" "inf-" cat "$tmp/web.html"
check "web shows where a project's code lives" "$repo" cat "$tmp/web.html"
check "web api serves the same view as json" '"status_counts"' curl -fsS "http://localhost:$web_port/api/dashboard"
check "web api includes prefixed refs" '"ref"' curl -fsS "http://localhost:$web_port/api/dashboard"
check_status "web 404s on an unknown path" 22 curl -fsS "http://localhost:$web_port/nope"

web_write() {
  curl -sS -w ' %{http_code}' -X POST "http://localhost:$web_port/api/tickets" \
    -d '{"title":"from the web","project":"claimy"}' "$@"
}
web_auth="Authorization: Bearer $(cat "$tmp/web-home/.tix/web-token")"
web_json="Content-Type: application/json"
check "web refuses a write without the token" "401" web_write -H "$web_json"
check "web refuses a cross-origin text/plain write" "403" web_write -H "Content-Type: text/plain" -H "Origin: http://evil.example"
check "web refuses a forged host" "403" web_write -H "$web_json" -H "$web_auth" -H "Host: evil.example"
check "web accepts a write with the token" "201" web_write -H "$web_json" -H "$web_auth"
check_absent "web log does not contain the token" "${web_auth##* }" cat "$tmp/web.log"

kill "$web_pid" 2>/dev/null || true
wait "$web_pid" 2>/dev/null || true
trap 'rm -rf "$tmp" 2>/dev/null || true' EXIT

# web service: install writes to ~/Library/LaunchAgents and loads a real agent,
# so the suite only exercises the read-only surface — that the subcommands are
# wired up and status reports every piece a person has to get right.
check "web advertises the always-on install" "install" "$tmp/tix" web --help
check "web install explains the hosts step" "/etc/hosts" "$tmp/tix" web install --help
if [[ "$(uname)" == "Darwin" ]]; then
  check "web status reports the port" "port:" "$tmp/tix" web status
  check "web status reports the hostname step" "tix.local" "$tmp/tix" web status
  check "web status reports which database it would serve" "$TIX_DB" "$tmp/tix" web status
else
  check "web install declines off macOS" "macOS-only" "$tmp/tix" web install
  check_status "web install off macOS exits non-zero" 1 "$tmp/tix" web install
fi

# graceful failures
check_status "init-agent without project exits non-zero" 1 "$tmp/tix" init-agent
check "list outside a registered repo still needs --project" "no project's repo path contains" "$tmp/tix" list
check_status "list without --project exits non-zero" 1 "$tmp/tix" list
check "rm outside a registered repo still needs --project" "no project's repo path contains" "$tmp/tix" rm "$parser"
check_status "rm without --project exits non-zero" 1 "$tmp/tix" rm "$parser"
check "rm requires an id" "ticket id is required" "$tmp/tix" rm --project zen
check_status "rm without id exits non-zero" 1 "$tmp/tix" rm --project zen
check "show rejects missing ticket" "no such ticket: 99" "$tmp/tix" show 99
check_status "show missing ticket exits non-zero" 1 "$tmp/tix" show 99
check "add requires a title" "ticket title is required" "$tmp/tix" add --project acme
check_status "add without title exits non-zero" 1 "$tmp/tix" add --project acme
check "add rejects both body inputs" "use either --body or --body-file" "$tmp/tix" add --project acme "bad body" --body inline --body-file "$tmp/body.txt"
check_status "add with both body inputs exits non-zero" 1 "$tmp/tix" add --project acme "bad body" --body inline --body-file "$tmp/body.txt"
check "list rejects invalid priority" "invalid priority" "$tmp/tix" list --project acme --priority nope
check_status "list with invalid priority exits non-zero" 1 "$tmp/tix" list --project acme --priority nope
check "list rejects negative limit" "limit must be >= 0" "$tmp/tix" list --project acme --limit -1
check_status "list with negative limit exits non-zero" 1 "$tmp/tix" list --project acme --limit -1
check "json fields reject unknown fields" "unknown field: missing" "$tmp/tix" show "$login" --json --fields missing
check_status "json fields with unknown field exits non-zero" 1 "$tmp/tix" show "$login" --json --fields missing
check "next with no open tickets reports error" "no open tickets" "$tmp/tix" next --project acme
check_status "next with no open tickets exits non-zero" 1 "$tmp/tix" next --project acme

# a plan's acceptance criteria are indexed and shown; no hook means tier 0
sbx_repo="$tmp/sandbox-repo"
mkdir -p "$sbx_repo/plans" "$tmp/plan-home"
"$tmp/tix" projects add sbxplan --key sp --repo-path "$sbx_repo" >/dev/null
add_ticket sp_id "add a ticket to plan" "[P2] planned" --project sbxplan "planned" --body "b"
sp_ref=$(ref "$sp_id")
printf -- '---\nticket: %s\nacceptance: [show lists acceptance]\n---\n' "$sp_ref" >"$sbx_repo/plans/$sp_ref.md"
check "plan indexes acceptance" "indexed" env HOME="$tmp/plan-home" "$tmp/tix" plan "$sp_id"
check "show lists acceptance" "show lists acceptance" "$tmp/tix" show "$sp_id"
check "show --json includes acceptance" '"acceptance":["show lists acceptance"]' "$tmp/tix" show "$sp_id" --json --compact

# extension frontmatter reaches hooks; a failing approve hook blocks approval
mkdir -p "$sbx_repo/.tix"
printf -- '---\nticket: %s\nacceptance: [hooks run]\ntests: [go test]\n---\n' "$sp_ref" >"$sbx_repo/plans/$sp_ref.md"
printf '#!/bin/sh\ncat >"$0.in"\necho "{\\"tier\\":1}"\n' >"$sbx_repo/.tix/plan-hook"
printf '#!/bin/sh\ncat >/dev/null\n[ "$TIX_HOOK" = approve ] || exit 2\nexit 1\n' >"$sbx_repo/.tix/approve-hook"
chmod +x "$sbx_repo/.tix/plan-hook" "$sbx_repo/.tix/approve-hook"
check_status "plan with extension frontmatter awaits review" 3 env HOME="$tmp/plan-home" "$tmp/tix" plan "$sp_id"
check "plan hook receives extension frontmatter" '"tests":["go test"]' cat "$sbx_repo/.tix/plan-hook.in"
check_absent "show --json omits extension frontmatter" '"tests"' "$tmp/tix" show "$sp_id" --json --compact
check_status "approve fails when the approve hook fails" 1 env HOME="$tmp/plan-home" "$tmp/tix" approve "$sp_id"
check "failed approve leaves the plan awaiting review" '"state":"awaiting_review"' "$tmp/tix" show "$sp_id" --json --compact
check "queue lists the plan awaiting review" "$(ref "$sp_id") [tier 1] planned (sbxplan, waiting" "$tmp/tix" queue
check "queue --project filters" "plans/$sp_ref.md" "$tmp/tix" queue --project sbxplan
printf '#!/bin/sh\ncat >/dev/null\n[ "$TIX_HOOK" = approve ]\n' >"$sbx_repo/.tix/approve-hook"
check "approve passes when the approve hook passes" "approved plan" env HOME="$tmp/plan-home" "$tmp/tix" approve "$sp_id"
check_absent "queue drops an approved plan" "$(ref "$sp_id")" "$tmp/tix" queue

# an approval holds only for the plan and ticket content it was given for
"$tmp/tix" edit "$sp_id" --priority 1 >/dev/null
check "priority edit keeps approval" '"state":"approved"' "$tmp/tix" show "$sp_id" --json --compact
"$tmp/tix" edit "$sp_id" --body "rewritten" >/dev/null
check "body edit revokes approval" '"state":"awaiting_review"' "$tmp/tix" show "$sp_id" --json --compact
check_status "approve refuses a ticket changed since it was planned" 1 env HOME="$tmp/plan-home" "$tmp/tix" approve "$sp_id"
check_status "re-planning the edited ticket awaits review" 3 env HOME="$tmp/plan-home" "$tmp/tix" plan "$sp_id"
check "approve records the actor" "approved plan" env HOME="$tmp/plan-home" "$tmp/tix" approve "$sp_id" --actor e2e-agent
check "approve event carries the actor" '"actor":"e2e-agent"' "$tmp/tix" show "$sp_id" --events --json --compact
echo "more" >>"$sbx_repo/plans/$sp_ref.md"
check_status "re-planning a changed plan file awaits review" 3 env HOME="$tmp/plan-home" "$tmp/tix" plan "$sp_id"
check_status "done exits 3 for a plan awaiting review" 3 env HOME="$tmp/plan-home" "$tmp/tix" done "$sp_id"
"$tmp/tix" approve "$sp_id" >/dev/null
echo "unplanned" >>"$sbx_repo/plans/$sp_ref.md"
check_status "check exits 3 for a plan changed since approval" 3 env HOME="$tmp/plan-home" "$tmp/tix" check "$sp_id"
check "a changed plan returns to review" '"state":"awaiting_review"' "$tmp/tix" show "$sp_id" --json --compact
check_status "done exits 3 for a plan changed since approval" 3 env HOME="$tmp/plan-home" "$tmp/tix" done "$sp_id"

# add --dry-run runs every add check and writes nothing; --json prints the ticket
"$tmp/tix" projects add dryrun >/dev/null
check_status "add --dry-run passes valid input" 0 "$tmp/tix" add --project dryrun "would add" -b "body" --dry-run
check "add --dry-run --json prints the would-be ticket" '{"title":"would add","body":"body","status":"open","priority":3,"project":"dryrun"}' "$tmp/tix" add --project dryrun "would add" -b "body" -p 3 --dry-run --json --compact
check_absent "add --dry-run writes no ticket" "would add" "$tmp/tix" list --project dryrun
check "add --dry-run reports a missing body" "Error: ticket body is required" "$tmp/tix" add --project dryrun "x" --dry-run
check_status "add --dry-run fails on a missing body" 1 "$tmp/tix" add --project dryrun "x" --dry-run
check "add --dry-run reports an unknown project" "Error: add failed: unknown project" "$tmp/tix" add --project nosuchproj "x" -b "b" --dry-run
check_status "add --dry-run fails on an unknown parent" 1 "$tmp/tix" add --project dryrun "x" -b "b" --parent 99 --dry-run
check "add --dry-run reports an unknown dependency" "no such ticket: 99 " "$tmp/tix" add --project dryrun "x" -b "b" --depends-on 99 --dry-run
check "add --dry-run reports an out-of-range priority" "Error: add failed: priority must be between 0 and 5, got 9" "$tmp/tix" add --project dryrun "x" -b "b" -p 9 --dry-run
check_status "add --dry-run refuses --create" 1 "$tmp/tix" add --project dryrun "x" -b "b" --dry-run --create
check "add -p 9 errors instead of defaulting" "priority must be between 0 and 5, got 9" "$tmp/tix" add --project dryrun "x" -b "b" -p 9
check "add -p -1 errors instead of defaulting" "priority must be between 0 and 5, got -1" "$tmp/tix" add --project dryrun "x" -b "b" -p -1
check_absent "out-of-range adds write nothing" '"title":"x"' "$tmp/tix" list --project dryrun --json --compact
dry_json=$("$tmp/tix" add --project dryrun "real add" -b "body" --json --compact)
dry_id=$(sed -E 's/^\{"id":"([^"]+)",.*/\1/' <<<"$dry_json")
check "add --json matches show --json" "$dry_json" "$tmp/tix" show "$dry_id" --json --compact

# tix rules prints the ticket template and the rule registry; add errors cite rule ids
check "rules prints the template" "## Acceptance criteria" "$tmp/tix" rules
check "rules prints the Estimate section" "## Estimate" "$tmp/tix" rules
check "rules prints the sizing rubric" "# Ticket sizing rubric" "$tmp/tix" rules
check "rules --json has the sizing rubric" '"sizing":"# Ticket sizing rubric' "$tmp/tix" rules --json --compact
check "rules prints every rule" "- priority-range (priority, error):" "$tmp/tix" rules
check "rules --json has the template" '{"template":"## Context' "$tmp/tix" rules --json --compact
check "rules --json lists rules" '{"id":"title-required","field":"title","description":"A ticket needs a non-empty title.","severity":"error"}' "$tmp/tix" rules --json --compact
check "add without a title cites its rule" "ticket title is required [title-required]" "$tmp/tix" add --project dryrun
check "add without a body cites its rule" "ticket body is required [body-required]" "$tmp/tix" add --project dryrun "x"
check "add with -p 9 cites its rule" "got 9 [priority-range]" "$tmp/tix" add --project dryrun "x" -b "b" -p 9

# tix add-batch is all or nothing, and indexes link tickets within the batch
small=$'## Estimate\\n100 lines.\\n'
big=$'## Estimate\\n900 lines.\\n'
printf '{"tickets":[{"title":"epic","body":"%s"},{"title":"child","body":"%s","parent_index":0},{"title":"later","body":"%s","depends_on_indexes":[1],"priority":1}]}' "$small" "$small" "$small" >"$tmp/batch-ok.json"
printf '{"tickets":[{"title":"fine","body":"%s"},{"title":"huge","body":"%s"}]}' "$small" "$big" >"$tmp/batch-big.json"
check_status "add-batch exits non-zero on an oversized batch" 1 "$tmp/tix" add-batch --project batchy --create --file "$tmp/batch-big.json"
check "add-batch rejects an oversized batch whole" "nothing was created" "$tmp/tix" add-batch --project dryrun --file "$tmp/batch-big.json"
check "add-batch --json reports every violation as JSON" '"rule":"estimate-over-limit"' "$tmp/tix" add-batch --project dryrun --file "$tmp/batch-big.json" --json
check_absent "a rejected batch writes no ticket" '"title":"fine"' "$tmp/tix" list --project dryrun --json --compact
check "add-batch --dry-run succeeds" "" "$tmp/tix" add-batch --project dryrun --file "$tmp/batch-ok.json" --dry-run
check_absent "add-batch --dry-run writes nothing" "child" "$tmp/tix" list --project dryrun
check "add-batch creates the batch" "created 3 in batchy" "$tmp/tix" add-batch --project batchy --create --file "$tmp/batch-ok.json"
epic_ref=$("$tmp/tix" list --project batchy | awk '/epic/ {print $1; exit}')
check "add-batch links the child to its epic" "child" "$tmp/tix" list --project batchy --parent "$epic_ref"
check "add-batch reads stdin" "created 3 in batchy" bash -c "'$tmp/tix' add-batch --project batchy < '$tmp/batch-ok.json'"

# a claimed parent with no approved plan stays open after its last child
printf '{"tickets":[{"title":"held parent","body":"%s"},{"title":"last child","body":"%s","parent_index":0}]}' "$small" "$small" >"$tmp/batch-held.json"
"$tmp/tix" add-batch --project held --create --file "$tmp/batch-held.json" >/dev/null
held_parent=$("$tmp/tix" list --project held | awk '/held parent/ {print $1; exit}')
held_child=$("$tmp/tix" list --project held | awk '/last child/ {print $1; exit}')
"$tmp/tix" edit "$held_parent" --status in_progress >/dev/null
check "done says why it left the parent open" "left open: it was claimed and has no approved epic plan" env HOME="$tmp/home" "$tmp/tix" done "$held_child"
check "the held parent stays in progress" '"status":"in_progress"' "$tmp/tix" show "$held_parent" --json --compact

# backup writes under HOME, so isolate it from the user's real one
check "backup writes a snapshot" "$tmp/backup-home/.backups/tix/snapshots/tix-" env HOME="$tmp/backup-home" "$tmp/tix" backup
# the scheduled run, without launchd: install would register a real agent
check_status "scheduled backup fails without a database" 1 env HOME="$tmp/backup-home" TIX_DB="$tmp/no-such.db" "$tmp/tix" backup run
check "scheduled backup records the failure" "finding database" cat "$tmp/backup-home/.tix/backup-status.json"
check_status "scheduled backup succeeds" 0 env HOME="$tmp/backup-home" "$tmp/tix" backup run
check "scheduled backup records the snapshot" '"snapshot":' cat "$tmp/backup-home/.tix/backup-status.json"
check_status "backup rejects a zero retention" 1 env HOME="$tmp/backup-home" "$tmp/tix" backup --keep-days 0
check "backup rejects a retention that would overflow" "--keep-days must be from 1 to" env HOME="$tmp/backup-home" "$tmp/tix" backup --keep-days 999999

echo
echo "all $pass checks passed"
