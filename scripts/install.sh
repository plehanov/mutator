#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
test -x "$ROOT/bin/mutator" || { echo "Сначала выполните make build" >&2; exit 1; }

share_link() {
    local source="$1" target="$2"
    mkdir -p -- "$(dirname -- "$target")"
    if [[ -L "$target" ]] && [[ "$(readlink -- "$target")" == "$source" ]]; then
        return
    fi
    if [[ -e "$target" || -L "$target" ]]; then
        echo "Не заменяю существующий файл: $target" >&2
        exit 1
    fi
    ln -s -- "$source" "$target"
    echo "$target -> $source"
}

# Исходники интеграций остаются в проекте; глобальные каталоги содержат ссылки.
share_link "$ROOT/bin/mutator" "$HOME/.local/bin/mutator"
share_link "$ROOT/integrations/skills/mutator" "$HOME/.agents/skills/mutator"
share_link "$ROOT/integrations/mcp/mutator.json" "$HOME/.agents/mcp/mutator.json"
echo "Установка завершена. Добавьте ~/.local/bin в PATH и подключите MCP в своём клиенте."
