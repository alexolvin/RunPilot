# Changelog

Формат: [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/).
Версии: semver (vMAJOR.MINOR.PATCH), источник — git-тег.

## [v0.3.0] — 2026-11-28

### Добавлено
- Telegram-форум: канал координатора в Telegram (команды, оповещения).
- SLEEPING-состояние сервера: оператор `sleep`/`wake`, липко к падениям health,
  живой /health сам возвращает UP; во сне аренды не выдаются, flap-алерты не гасят.
- Узел читает у прокси нагрузку (proxy_load): InFlight + Tenants → карточка сервера
  (веб-мониторинг). Пробы — только не-активностный путь (/health, /metrics, /v1/models).
- `external_occupies_slot` (по умолчанию true): внешний клиент прокси не занимает слот.
- Имя модели прокси `runpilot` (настройка сервера + allowed_models гейта).

### Удалено
- Ввод (стартовый промпт + очередь) и терминал из веба: панель кодера читает,
  управление остаётся через tmux на узле. Терминал xterm + трансляция панелей убраны.
- Пустая/стартовая настройка `web.terminal_*` (миграция 027, терпимый LoadWorkingInto).

## [Unreleased]

### Удалено
- `scripts/owner/gate-add-runpilot.sh`:
  1. ключ ставился в неверное место (секция, а не в allowed_models);
  2. regex не учитывал вllm-лейблы и дробные версии в строках конфигa;
  3. копии на машинах разошлись (3p14 и vzu5);
  4. dry-run выводил результат, отличный от реального применения.

### Добавлено
- W15: медиа через RunPilot — шлюз пропускает image_url/video_url, модальности
  серверов (input_modalities), окно контекста (max_model_len).
- W15: объявление модальностей сессиям Qwen Code (system-settings.json),
  перезапуск кодера (restart-agent), doctor qwen_system_settings.
- W15: учёт версий — git-тег vMAJOR.MINOR.PATCH (единственный источник),
  `make release BUMP=patch|minor|major`.

## [v0.1.0] — 2026-10-11

Первый релиз. RunPilot: очередь Qwen Code-кодеров в tmux по слотам локальных
AI-серверов.
