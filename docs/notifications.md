# Фоновый запуск и уведомления

Механизм общий для CLI, MCP и других клиентов. Mutator может отправить HTTP POST или вызвать указанную программу, передав событие в её stdin. Он не зависит от OpenCode и не создаёт для проекта отдельный skill.

## Запуск одним вызовом

```bash
mutator mutation run-external --workspace /srv/checks \
  --config /srv/project/external-engine.json --mutants change-a,change-b
```

Команда проверяет конфиги, готовит пакет, запускает сценарий и возвращает окончательный отчёт. M0 и точное покрытие списка проверяются по прежним правилам моста. Пустой список не означает полный прогон.

Для фонового режима укажите доставку:

```bash
mutator mutation run-external --workspace /srv/checks \
  --config /srv/project/external-engine.json --mutants change-a,change-b \
  --detach --notify /srv/client/notify.json
```

Ответ содержит `run`, `batch`, `monitor_pid`, `report`, `report_uri`, `completion` и состояние `notification`. Сначала `complete: false`: запуск монитора не означает завершения проверок.

Монитор работает отдельным локальным процессом и продолжает ждать после закрытия CLI/MCP-соединения. Он сохраняет итог, записывает событие и делает одну попытку доставки.

Без callback фоновый запуск требует явного отказа от доставки:

```bash
mutator mutation run-external --workspace /srv/checks \
  --config /srv/project/external-engine.json --mutants change-a,change-b \
  --detach --no-notify
```

В этом режиме остаются файлы результата, но уведомление не отправляется. Доставка имеет статус `not_configured`, а не `delivered`.

## HTTP POST

Пример `notify.json`:

```json
{
  "version": 1,
  "webhook": "https://ci.example.org/mutator/events",
  "headers_env": {"Authorization": "MUTATOR_NOTIFY_AUTH"},
  "timeout_sec": 10
}
```

В `MUTATOR_NOTIFY_AUTH` передайте полное значение заголовка, например схему авторизации и токен. Для MCP эта переменная должна быть доступна процессу сервера. В снимке конфига сохраняется имя переменной, не её значение.

Допускаются HTTP и HTTPS. Для удалённой доставки используйте HTTPS; HTTP подходит для доверенного локального приёмника. Редиректы не выполняются, логин и пароль внутри URL запрещены. Заголовки можно задать через `headers`, но секреты лучше передавать через `headers_env`.

Mutator отправляет JSON с `Content-Type: application/json` и `X-Mutator-Event-ID`. Доставка подтверждается только ответом HTTP 2xx. Это подтверждение приёма callback, не доказательство, что человек увидел уведомление или приложение его обработало.

## Команда с JSON в stdin

```json
{
  "version": 1,
  "command": ["/usr/bin/python3", "/srv/client/on-complete.py"],
  "timeout_sec": 10
}
```

Команда должна быть доверенной и иметь абсолютный путь к исполняемому файлу. Аргументы передаются без shell; shell можно указать явно. Рабочая папка команды — каталог `run`. Событие приходит одним JSON в stdin. stdout/stderr сохраняются в `notification.log` с ограничением 64 KiB на попытку.

Код `0` подтверждает доставку. Ненулевой код или тайм-аут означают её сбой. Команда должна завершаться сама, а не оставлять фоновый процесс. При тайм-ауте Mutator завершает её группу процессов; это не песочница для недоверенного кода.

В конфиге нужно выбрать ровно один способ: `webhook` или `command`. Срок доставки по умолчанию 10 с, допустимый максимум — 60 с. Callback запускается вне рабочего пула: не используйте его для тяжёлых проверок.

## Событие и файлы

Событие содержит:

- `id` — постоянный идентификатор для удаления дублей на стороне получателя;
- `type` — `mutator.external.completed` или `mutator.external.monitor_stopped`;
- `complete`, `success`, `execution_status`;
- `workspace`, `batch`, `run`, `report`, `report_uri`.

Пути и итог проверки передаются только настроенному получателю. Исходники, определения мутантов, команды и окружение в событие не включаются. Ссылка `file://` указывает файл на машине Mutator; она не открывает сетевой доступ к отчёту.

В каталоге запуска:

| Файл | Назначение |
|---|---|
| `summary.json` | Итог проверок вместе с состоянием доставки |
| `completion.json` | Сохранённое событие; само по себе не подтверждает доставку |
| `notification.json` | `pending`, `delivered`, `failed`, `unknown` или `not_configured`, номер попытки и ошибка |
| `notification.log` | Вывод команды callback |
| `monitor.log` | Вывод фонового монитора |

Ошибки доставки не меняют результат проверок. Возможны одновременно `success: true` и `notification.status: failed`. Сначала проверяйте `complete`; до завершения значение `success` не является итогом.

Если монитор перестал ждать раньше завершения, он отправляет `mutator.external.monitor_stopped` с `complete: false`, а не ложное событие завершения. Задачи при этом не отменяются автоматически. Для фонового монитора срок ожидания — до 7 дней. Перезагрузка машины или принудительное завершение процесса могут прервать монитор; автоматического восстановления и гарантированной доставки при этом нет.

## Статус и ожидание без повторного запуска

```bash
mutator mutation report-external --workspace /srv/checks --run /absolute/run
mutator mutation wait-external --workspace /srv/checks --run /absolute/run --wait-timeout-sec 3600
```

Во время работы `report-external` возвращает код `0`, `complete: false` и состояние `pending`, `queued` или `running`. Это обычный статус, не ошибка. Завершённый неуспех возвращает код `1`.

`wait-external` ждёт локально, без повторной отправки пакета. Для запуска через `run-external` он ждёт также окончания попытки доставки. Тайм-аут ожидания возвращает код `4`, прерывание — `130`; задачи не отменяются. Повторный запуск `run-external` создаёт новый прогон, а не продолжает ожидание старого.

## Повторить только доставку

```bash
mutator mutation notify-external --workspace /srv/checks --run /absolute/run \
  --notify /srv/client/notify.json
```

Команда использует уже сохранённое событие с тем же `id` и увеличивает номер попытки. Проверки не запускаются повторно. При подтверждённой доставке код выхода `0`, при её ошибке — `2`.

Автоматических повторов доставки нет. При сетевом тайм-ауте получатель мог принять событие, даже если подтверждение не дошло. Приёмник должен удалять дубли по `id`. Гарантии «ровно один раз» нет.

## MCP

- `mutator_mutation_external_run`: `workspace`, абсолютный `config`, строка `mutants`; необязательные `detach`, абсолютный `notify`, `no_notify`, `wait_timeout_sec`.
- `mutator_mutation_external_report`: `workspace`, абсолютный `run`; незавершённый прогон не помечается ошибкой MCP.
- `mutator_mutation_external_wait`: `workspace`, абсолютный `run`, необязательный `wait_timeout_sec`.
- `mutator_mutation_external_notify`: `workspace`, абсолютные `run` и `notify`; повторяет только доставку.

При `detach: true` обязателен `notify` либо явный `no_notify: true`. Одновременно задавать их нельзя. Клиенту с коротким временем вызова лучше использовать фон и callback, а не держать синхронный RPC.

## Короткие команды Makefile

В исходниках или распакованном пакете:

```bash
make help
make mutation-run WORKSPACE=/srv/checks ENGINE_CONFIG=/srv/project/engine.json MUTANTS=change-a,change-b
make mutation-background WORKSPACE=/srv/checks ENGINE_CONFIG=/srv/project/engine.json MUTANTS=change-a,change-b NOTIFY_CONFIG=/srv/client/notify.json
make mutation-status WORKSPACE=/srv/checks RUN=/absolute/run
make mutation-wait WORKSPACE=/srv/checks RUN=/absolute/run WAIT_TIMEOUT_SEC=3600
make mutation-notify WORKSPACE=/srv/checks RUN=/absolute/run NOTIFY_CONFIG=/srv/client/notify.json
```

Есть также `mutation-validate` и `mutation-prepare` с теми же `WORKSPACE`, `ENGINE_CONFIG`, `MUTANTS`. Для явного отказа от фоновой доставки задайте `NO_NOTIFY=1`. Готовый бинарник нужен заранее: `make build` в исходниках или бинарник из архива. Эти цели не вызывают Go и не пересобирают программу; другой бинарник можно указать через `MUTATOR`.
