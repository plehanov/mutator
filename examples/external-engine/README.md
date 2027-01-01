# Внешний движок: синтетический пример

`engine.py` имитирует самостоятельный движок мутаций. Он делает M0, создаёт свои временные копии и возвращает точные результаты через JSON. Материалов внешних проектов нет.

Настройте существующий workspace: добавьте в `tools.executables` его `configs/host.json` путь `python` к своему Python 3. Бюджет задачи — 64 MiB для всего дерева процессов. Режим CPU и права cgroups настройте по [инструкции](../../docs/project-setup.md).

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

Положительная пара должна дать `success: true`, счётчики `baseline_clean=1`, `killed=1`, `equivalent=1`.

Для отрицательной проверки подготовьте новый пакет в **том же workspace** с `surviving-change,syntax-error`. Ожидается неуспех: один выживший и одна ошибка сборки, не поломка пула.

Движок примера последовательный. В реальном мосте внутреннюю параллельность нужно согласовать с `request.threads`/`MUTATOR_THREADS`, а память зарезервировать на весь запуск.

Контракт подключения: [существующие движки](../../docs/external-engine.md).
