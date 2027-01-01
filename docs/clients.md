# CLI, сценарии и Python

## Основной сценарий

Файл клиента:

```json
{
  "version": 1,
  "batch": "checks-42",
  "selection": {"groups": ["smoke"]},
  "wait_timeout_sec": 60
}
```

`catalog`, `tools`, `heuristics` необязательны. Относительные пути в сценарии считаются от его файла. Если `catalog` не задан, используется `<workspace>/configs/catalog.json`. Если `batch` отсутствует, создаётся уникальный ID.

```bash
mutator scenario --workspace /srv/checks --scenario /srv/client/scenario.json --json
```

Mutator проверяет выборку, сохраняет снимок, отправляет её в очередь, при необходимости запускает отдельный systemd-сервис и ждёт только свой пакет. Весь цикл выполняется локально: никаких вызовов модели и подписки для опроса не требуется.

В stdout — один JSON:

```json
{
  "version": 1,
  "batch": "checks-42",
  "finished": true,
  "success": true,
  "elapsed_sec": 3.5,
  "statuses": {"succeeded": 4},
  "counts": {"checks_passed": 4},
  "failures": [],
  "artifacts_dir": "/srv/checks/out/artifacts",
  "logs": {
    "checks-42.unit-tests": "/srv/checks/out/artifacts/checks-42.unit-tests/attempt-1/output.log"
  },
  "report_json": "/srv/checks/out/scenarios/checks-42/report.json",
  "report_markdown": "/srv/checks/out/scenarios/checks-42/report.md",
  "heuristics": "/srv/checks/out/scenarios/checks-42/heuristics.json"
}
```

При ошибке конфигурации итогового JSON может не быть: причина в stderr. При истечении ожидания выводится `finished: false`, а работающие задачи **не отменяются**.

### Где логи и как повторять дельту

`artifacts_dir` — корень артефактов текущего `state_dir`, `logs` — точные пути логов задач, для которых уже была попытка запуска. Это карта путей, а не содержимое логов. Для каждой неуспешной задачи путь также есть в `failures[].log`.

По умолчанию лог: `<workspace>/out/artifacts/<batch>.<job>/attempt-N/output.log`. Если `state_dir` изменён, используйте возвращённые пути, а не предполагайте `out/`. Сводки сценария лежат отдельно, в `<state_dir>/scenarios/<batch>/`; подпапки `jobs/*.log` там нет.

```bash
mutator logs --workspace /srv/checks --id checks-42.unit-tests --tail-bytes 16384
```

Для нового состава создайте новый сценарий или выборку в существующем настроенном workspace. При необходимости передайте другой `catalog` в сценарии. Новый workspace на каждую дельту не нужен; не переинициализируйте рабочие конфиги.

Статус `failed` означает неуспешную команду, не обязательно сбой самого пула. Для мутантов различайте выжившие, ошибки сборки и инфраструктурные ошибки по предметному отчёту адаптера. Не объявляйте проблемный шард успешным только потому, что его неуспех ожидался. [Готовый мост существующего движка](external-engine.md).

### Коды завершения сценария

| Код | Значение |
|---:|---|
| 0 | Пакет завершился успешно либо фоновый монитор создан |
| 1 | Пакет завершился с неуспешными задачами |
| 2 | Неверный ввод или ошибка до этапа ожидания |
| 3 | Пул не работает, пакет не завершён |
| 4 | Истёк срок ожидания клиента; задачи могут продолжаться |
| 130 | Ожидание прервано сигналом; задачи не отменены |

Это контракт команды `scenario`; прочие команды могут возвращать общий ненулевой код.

### Фоновый режим

```bash
mutator scenario --workspace /srv/checks --scenario ./scenario.json --detach --json
```

Возвращает ID пакета, PID монитора и путь к `summary.json`. Монитор сам дождётся результата и сохранит итог, даже если вызывающая программа завершилась. Не путайте PID монитора с PID рабочего пула.

Повтор с тем же `batch` и теми же входами продолжает наблюдение, не отправляя пакет повторно. Другая выборка с тем же ID запрещена. Для нового прогона используйте новый ID или не задавайте его.

## Python без SDK

```python
import json
import subprocess

result = subprocess.run(
    ["mutator", "scenario", "--workspace", "/srv/checks",
     "--scenario", "/srv/client/scenario.json", "--json"],
    capture_output=True, text=True, check=False,
)
if not result.stdout.strip():
    raise RuntimeError(result.stderr)
summary = json.loads(result.stdout)
print(summary["success"], summary["report_markdown"])
```

Готовый клиент: [`examples/python/client.py`](../examples/python/client.py). Не используйте `shell=True`. Не выбрасывайте stdout при ненулевом коде: там может находиться полезный итог с ошибками задач.

## Команды низкого уровня

| Команда | Назначение |
|---|---|
| `init` | Создать начальную структуру, не заменяя файлы |
| `validate` | Разрешить выборку и проверить пути, без исполнения |
| `run` | Работать контроллером пула в подготовленной cgroup |
| `submit` | Добавить выбранные проверки или одиночный `--job` |
| `status` | Один снимок |
| `watch` | Поток снимков, до завершения пакета или сигнала |
| `logs` | Последние байты лога задачи |
| `report` | Текущий отчёт |
| `heuristics` | Экспорт подсказок |
| `pause` / `resume` | Остановить/возобновить новые запуски |
| `cancel --id` | Отменить одну задачу |
| `mcp` | MCP по stdio |
| `version` | Версия |

Общий параметр — `--workspace`. Выбор: `--group`, `--test`, `--match`, `--exclude`, `--selection`, `--all`. Значения групп и тестов разделяются запятыми.

```bash
mutator validate --workspace ./checks --match screen=dashboard,feature=validation
mutator submit --workspace ./checks --group validation --batch checks-43
mutator watch --workspace ./checks --batch checks-43 --json
mutator status --workspace ./checks --batch checks-43 --json
mutator logs --workspace ./checks --id checks-43.validate-input --tail-bytes 16384
mutator pause --workspace ./checks
mutator resume --workspace ./checks
mutator cancel --workspace ./checks --id checks-43.validate-input
```

`--json` у `watch`/`run` — JSONL, у `scenario` — один итог, у `status` — один снимок. В потоках есть монотонный `sequence` внутри workspace. Поток снимков не является журналом воспроизведения всех событий.

## Состояния задачи

`queued`, `running`, `succeeded`, `failed`, `oom`, `timed_out`, `cancelled`, `interrupted`, `blocked`, `rejected`.

Прерванные при сбое задачи не повторяются автоматически. Новый прогон — новый ID. Задачи с неуспешными зависимостями блокируются. В режиме ожидания новых пакетов отсутствующая зависимость может появиться позже; при `exit_when_idle: true` она блокирует задачу.
