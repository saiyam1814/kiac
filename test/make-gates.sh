#!/bin/sh
# A compiler/module download failure must never be a passing tidy check or
# be diagnosed as a stale embedded asset. Does not download or compile.
set -eu
cd "$(dirname "$0")/.."
sandbox=$(mktemp -d)
trap 'rm -rf "$sandbox"' EXIT
cat > "$sandbox/go" <<'FAKE'
#!/bin/sh
printf '%s\n' 'fixture: Go toolchain unavailable' >&2
exit 42
FAKE
chmod +x "$sandbox/go"
for target in tidy-check gpu-agent-tidy-check edge-proxy-check gpu-agent-check; do
    if PATH="$sandbox:$PATH" MAKEFLAGS= make "$target" >"$sandbox/log" 2>&1; then
        echo "$target succeeded with a failing Go toolchain" >&2
        exit 1
    fi
    # A single tool invocation proves the recipe stops before later steps.
    if [ "$(grep -cF 'fixture: Go toolchain unavailable' "$sandbox/log")" != 1 ] ||
       grep -qF 'is stale' "$sandbox/log"; then
        cat "$sandbox/log" >&2
        echo "$target did not surface the first toolchain error" >&2
        exit 1
    fi
done
