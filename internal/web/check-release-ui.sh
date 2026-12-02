#!/usr/bin/env bash
set -euo pipefail

binary=$1
bundle=${2%/}
index="$bundle/index.html"
if [[ ! -s "$index" ]] ||
  ! grep -Eq 'src="/assets/[^"]+\.js"' "$index" ||
  ! grep -Eq 'href="/assets/[^"]+\.css"' "$index"; then
  echo "Production frontend missing: expected an index.html with bundled JavaScript and CSS in $bundle" >&2
  exit 1
fi
while IFS= read -r asset; do
  if [[ ! -s "$bundle$asset" ]]; then
    echo "Production frontend missing asset $asset" >&2
    exit 1
  fi
done < <(grep -Eo '(src|href)="/assets/[^"]+"' "$index" | cut -d '"' -f 2)

scratch=$(mktemp -d)
cat > "$scratch/web.yaml" <<EOF
listen: 127.0.0.1:0
public_url: http://localhost
state_dir: $scratch
socket: $scratch/control.sock
EOF
TZ='' "$binary" -config "$scratch/web.yaml" -log-level info web > "$scratch/web.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; cat "$scratch/web.log"; rm -rf "$scratch"' EXIT

for _ in {1..100}; do
  listen=$(sed -n 's/.*msg="web panel serving" listen=\(127\.0\.0\.1:[0-9][0-9]*\) .*/\1/p' "$scratch/web.log")
  if [[ -n "$listen" ]] || ! kill -0 "$pid" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
if [[ -z "$listen" ]]; then
  echo "The release binary did not start its web panel" >&2
  exit 1
fi

while IFS= read -r -d '' file; do
  route=${file#"$bundle/"}
  if [[ "$route" == index.html ]]; then
    route=
  fi
  if ! curl --noproxy '*' -fsS --max-time 5 "http://$listen/$route" | cmp -s "$file" -; then
    echo "The release binary did not serve the production frontend at /$route" >&2
    exit 1
  fi
done < <(find "$bundle" -type f ! -name '.gitkeep' -print0)
