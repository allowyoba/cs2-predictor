# Документация проекта

Документы описывают реализацию текущей ветки. Состояние релиза, запущенного образа
и применённых миграций проверяется отдельно; эти страницы не являются отчётом о
проверке production.

| Задача | Документ | Источник проверки |
|---|---|---|
| Запуск и основные функции | [README.ru.md](../README.ru.md), [README.md](../README.md) | Makefile, команды бота, composition root |
| Первоначальная настройка, повторные опросы и баллы | [Памятка администратора](../README.ru.md#настройка-группы-голосованием) | Панель управления группой в Telegram |
| Опрос закрылся без итогов | [OBSERVABILITY.md](OBSERVABILITY.md#settings-surveys) | Метрики БД, правила оповещений и очередь доставки |
| Коэффициенты и рейтинги | [ODDS_MODES.md](ODDS_MODES.md) | Режимы публикации и расчёта |
| Переменные и значения по умолчанию | [CONFIGURATION.md](CONFIGURATION.md), [.env.example](../.env.example) | `internal/app/config.go` |
| Деплой, SSH, backup и rollback | [Ansible README](../ansible/README.md) | workflows, playbooks и roles |
| Хранение и миграции | [DATABASE.md](DATABASE.md) | PostgreSQL adapters и миграции |
| Mini App: запуск, экраны, ограничения | [Mini App README](miniapp/README.md) | встроенные assets и handlers |
| Mini App: работающий API | [API.md](miniapp/API.md) | `internal/app/httpapi/router.go` |
| Доступ и платежи | [SECURITY.md](miniapp/SECURITY.md) | initData, access, donation handlers |
| Изображения | [TEAM_LOGOS.md](miniapp/TEAM_LOGOS.md) | LogoMirror и image endpoints |
| Продукт и планы | [TECH_SPEC_v2.md](miniapp/TECH_SPEC_v2.md) | явно разделены реализованное и дальнейшее развитие |
| Дизайн | [DESIGN_SYSTEM.md](miniapp/DESIGN_SYSTEM.md), [FIGMA_HANDOFF.md](miniapp/FIGMA_HANDOFF.md) | рекомендации и исторические образцы |
| Визуальная приёмка | [QA_LAYOUT.md](miniapp/QA_LAYOUT.md) | перечень обязательных проверок, не сертификат текущего UI |
| Правила работы в репозитории | [AGENTS.md](../AGENTS.md) | требования владельца |

## Как поддерживать актуальность

Меняете маршрут — обновляйте API и клиент. Меняете настройку или default —
сверяйте конфигурационный справочник, `.env.example` и путь переменной через
Actions → Ansible → Compose → приложение. Новую функцию описывайте в обоих
корневых README. Новые тексты интерфейса проверяйте для RU и EN.

Пример с вымышленным payload не выдаём за реальный API; цель производительности
или accessibility не выдаём за измеренный результат. Для новой внешней зависимости
проверяем первичную документацию; версии зависимостей берём из файлов проекта.

Перед завершением изменения запускаем `make check` и `make test-integration`;
для deployment-конфигурации дополнительно `make deploy-check`.
