# Внешний движок: синтетический пример

`engine.py` показывает подключение самостоятельного движка мутаций. Он выполняет M0, создаёт временные копии и возвращает результаты через JSON. Материалов внешних проектов в примере нет.

Используйте настроенный workspace. В поле `tools.executables` его файла `configs/host.json` добавьте имя `python` с путём к своему Python 3. Лимит задачи — 64 MiB для неё самой и всех дочерних процессов. Режим CPU и права cgroups настройте по [инструкции](../../docs/project-setup.md).

Из корня Mutator:

```bash
mutator mutation validate-external --workspace /srv/checks \
  --config "$PWD/examples/external-engine/config.json" \
  --mutants arithmetic-change,equivalent-change

mutator mutation prepare-external --workspace /srv/checks \
  --config "$PWD/examples/external-engine/config.json" \
  --mutants arithmetic-change,equivalent-change
```

Это только подготовка. Передайте возвращённый `scenario` в обычный `mutator scenario` или MCP `mutator_scenario`, используя тот же workspace. Затем выполните:

```bash
mutator mutation report-external --workspace /srv/checks --run /absolute/run/from/prepare
```

Для этой пары ожидаются `success: true` и счётчики `baseline_clean=1`, `killed=1`, `equivalent=1`.

Чтобы проверить обработку ошибок, подготовьте новый пакет в **том же workspace** с `surviving-change,syntax-error`. Ожидается неуспешный итог: один выживший и одна ошибка сборки. Это не означает поломку пула.

Движок примера выполняет проверки последовательно. В своём мосте ограничьте внутреннюю параллельность по `request.threads`/`MUTATOR_THREADS` и зарезервируйте память на весь запуск.

Контракт подключения: [существующие движки](../../docs/external-engine.md).
