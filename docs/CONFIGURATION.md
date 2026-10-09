# Конфигурация

Источник defaults и валидации — [config.go](../internal/app/config.go).
[.env.example](../.env.example) — шаблон локального запуска; секреты в него не добавляем.
Пустое optional-значение трактуется как отсутствие и использует default.
Обязательный секрет с пустым значением не допускается.

## Запуск

| Переменная | Default / назначение |
|---|---|
| `TELEGRAM_BOT_TOKEN` | Обязательный секрет |
| `TELEGRAM_WEBHOOK_SECRET` | Обязательный секрет webhook |
| `PANDASCORE_TOKEN` | Обязательный секрет каталога |
| `PORT` | `8080` |
| `DATABASE_URL` | `postgresql://localhost:5432/cs2predictor` |
| `DATABASE_USER`, `DATABASE_PASSWORD` | `cs2predictor` для локального запуска; не production-пароль |
| `DATABASE_POOL_SIZE` | `25` |
| `APP_LOG_LEVEL` | `INFO` |
| `APP_SCHEDULING_ENABLED` | `true` |
| `APP_JOB_TIMEOUT` | `2m` на запуск job |
| `DEPLOY_NOTIFY_CHAT_IDS` | Пустой список; числовые ID root-операторов и получателей оповещений |
| `MINIAPP_URL` | Пусто в приложении; Ansible задаёт `https://<CADDY_DOMAIN>/app/` |

`make run` читает `.env`; `go run ./cmd/bot` сам файл не загружает — переменные
должны быть в окружении процесса. Development Compose задаёт параметры соединения
бота с контейнером PostgreSQL. `POSTGRES_PASSWORD` — параметр Compose, а не прямой
ключ `LoadConfig`; локально обе стороны используют `cs2predictor`, если он отсутствует.
Production требует сильный `POSTGRES_PASSWORD` и `CADDY_DOMAIN` дополнительно к трём
секретам приложения.

## Синхронизация и HTTP

| Переменная | Default |
|---|---|
| `SYNC_EVENTS_DELAY_MS` | `3600000` — 1 час |
| `SYNC_MATCHES_DELAY_MS` | `180000` — 3 минуты |
| `SYNC_MATCHES_COLD_INTERVAL_MS` | `1800000` — 30 минут |
| `SYNC_POLL_CLOSE_DELAY_MS` | `5000` |
| `DIGEST_CHECK_DELAY_MS` | `60000` |
| `OUTBOX_DELAY_MS`, `OUTBOX_BATCH_SIZE` | `2000`, `50` |
| `PANDASCORE_PAGE_SIZE`, `PANDASCORE_EVENT_BATCH_SIZE`, `PANDASCORE_MAX_CONCURRENCY` | `100`, `50`, `4` |
| `PANDASCORE_MATCH_WINDOW_PAST`, `PANDASCORE_MATCH_WINDOW_FUTURE` | `48h`, `720h` |
| `HTTP_CONNECT_TIMEOUT`, `HTTP_READ_TIMEOUT`, `HTTP_RESPONSE_TIMEOUT` | `5s`, `10s`, `10s` |
| `WEBHOOK_RATE_LIMIT_RPS`, `WEBHOOK_RATE_LIMIT_BURST` | `20`, `40` |
| `WATCHDOG_INTERVAL`, `WEBHOOK_BACKLOG_ALERT` | `5m`, `100` |

Ключи `_MS` принимают целое число миллисекунд. Duration-ключи принимают строки Go
вроде `30s`, `2m`, `24h`. `SYNC_MATCHES_COLD_INTERVAL_MS=0` запрашивает все турниры
на каждой синхронизации. Окно прошлого должно покрывать простой, чтобы получить
результаты матчей, завершившихся без работающего бота.

`COMPETITION_PROVIDERS_ORDER=PANDASCORE`; defaults здоровья: startup grace `2m`,
max staleness `2h`. Circuit breaker: threshold `3`, base delay `30s`, max delay `15m`.
Ключи имеют префикс `COMPETITION_PROVIDERS_` и перечислены в `.env.example`.
Base URL для Telegram/PandaScore задаются `TELEGRAM_BASE_URL`, `PANDASCORE_BASE_URL`.

## Напоминания и оповещения

| Переменная | Default / особое значение |
|---|---|
| `EVENT_EVE_LEAD` | `24h`; отрицательное выключает уведомление о скором старте |
| `POLL_REMINDER_LEAD` | `30m`; ноль выключает pre-close job |
| `POLL_REMINDER_CHECK_DELAY` | `1m` |
| `POLL_REMINDER_PARTICIPANT_WINDOW` | `1440h` — 60 дней |
| `HOST_ALERT_MEMORY`, `HOST_ALERT_DISK` | `0.90`, `0.85`; доля от 1, ноль выключает |
| `HOST_ALERT_LOAD_PER_CPU` | `4`; ноль выключает |

Переменные не включают пользовательские opt-in сами по себе. Переключатели
сохраняются в `notification_preference`; отсутствие записи означает выключено,
кроме запрошенных владельцем операторских уведомлений о добавлении/удалении бота
из группы — они включены по умолчанию и допускают явное отключение.
Не путайте runtime-оповещения с прямым сообщением Ansible об ошибке deploy:
последнее использует список получателей из Actions и не читает переключатели бота.

## Retention

| Переменная | Default |
|---|---|
| `RETENTION_SWEEP_INTERVAL` | `2h`; ноль выключает sweep |
| `RETENTION_PROCESSED_UPDATES_TTL` | `24h` |
| `RETENTION_PUBLISHED_OUTBOX_TTL` | `120h` — 5 дней, для опубликованных и discarded записей |
| `RETENTION_RESOLVED_REQUESTS_TTL` | `720h` — 30 дней |
| `RETENTION_ADMIN_ACTIONS_TTL` | `2160h` — 90 дней |
| `RETENTION_PROCESSED_UPDATES_MAX_ROWS` | `500000` |
| `RETENTION_PUBLISHED_OUTBOX_MAX_ROWS` | `200000` |

TTL=0 отключает возрастную очистку этой таблицы; row cap=0 отключает ограничение
числом записей отдельно. Неоплаченные счета имеют отдельный фиксированный срок
7 дней в sweep. Меню групп — отдельная job каждые 10 минут со сроком жизни 47 часов;
переменной настройки для него сейчас нет.

## Дополнительные источники

| Источник | Включение и default | Остальные настройки |
|---|---|---|
| Valve VRS | `VALVE_VRS_ENABLED=true` | `VALVE_VRS_SYNC_INTERVAL=6h` |
| HLTV / Valve через Apify | `HLTV_ENABLED=false` | `APIFY_TOKEN`, `APIFY_RANKING_CHECK_INTERVAL=1h`, `APIFY_MAX_TEAMS=100` |
| GRID | `GRID_ENABLED=false` | `GRID_API_KEY`, `GRID_SYNC_INTERVAL=3h` |
| Liquipedia | `LIQUIPEDIA_ENABLED=false` | `LIQUIPEDIA_API_KEY`, `LIQUIPEDIA_SYNC_INTERVAL=24h` |

Включённый провайдер требует свой ключ, если это предусмотрено валидацией.
Apify check interval — частота проверок/получения результата, а не обещание запуска
платной задачи каждый час. Перед включением проверяйте фактические права API и
тариф поставщика; этот справочник не фиксирует цены или готовность внешнего аккаунта.
PandaScore остаётся источником событий, расписания и результата.

Ограничения `/idea`: `FEEDBACK_MAX_CHARS=1000`, `FEEDBACK_COOLDOWN=2m`,
`FEEDBACK_QUOTA=5`, `FEEDBACK_QUOTA_WINDOW=24h`, `FEEDBACK_FLOOD_ATTEMPTS=10`,
`FEEDBACK_FLOOD_WINDOW=10m`. Их нельзя отключить нулём.

## Путь production-переменных

Ручное добавление строки в server `.env` не делает её поддержанной настройкой
workflow: Ansible переписывает файл при каждом deploy, а Compose должен передать
ключ контейнеру. Точный поддержанный набор проверяйте по:

1. [.github/workflows/deploy.yml](../.github/workflows/deploy.yml).
2. [application_deploy/tasks/main.yml](../ansible/roles/application_deploy/tasks/main.yml).
3. [compose.prod.yml](../docker/compose.prod.yml).
4. [config.go](../internal/app/config.go).

Backup/SSH/registry-параметры читает Ansible, не приложение; они описаны в
[deployment reference](../ansible/README.md#github-production-environment).
