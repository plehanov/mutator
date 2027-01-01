#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
test -x "$ROOT/bin/mutator" || { echo "Сначала выполните make build" >&2; exit 1; }
VERSION="$("$ROOT/bin/mutator" version)"
ARCH="$("${GO:-go}" env GOARCH)"
NAME="mutator-$VERSION-linux-$ARCH"
mkdir -p "$ROOT/dist"
STAGE="$(mktemp -d)"
trap 'rm -rf -- "$STAGE"' EXIT
mkdir -p "$STAGE/$NAME/bin" "$STAGE/$NAME/scripts"
cp "$ROOT/bin/mutator" "$STAGE/$NAME/bin/"
cp "$ROOT/scripts/install.sh" "$STAGE/$NAME/scripts/"
cp "$ROOT/README.md" "$ROOT/AUTHORS.md" "$ROOT/Makefile" "$STAGE/$NAME/"
# Фильтры применяются до копирования: окружение может создать метаданные внутри примеров.
tar -C "$ROOT" --exclude=.git --exclude=.opencode --exclude=.agents \
  --exclude=.local --exclude=AGENTS.md --exclude=__pycache__ --exclude=work --exclude=out \
  -cf - docs integrations examples/basic examples/mutation examples/external-engine examples/python \
  | tar -C "$STAGE/$NAME" -xf -
tar -C "$STAGE" -czf "$ROOT/dist/$NAME.tar.gz" "$NAME"
(cd "$ROOT/dist" && sha256sum "$NAME.tar.gz" > "$NAME.tar.gz.sha256")
echo "$ROOT/dist/$NAME.tar.gz"
