-- 032_api_client_allowed_models: список допустимых имён моделей API-клиента
-- (CSV, как allowed_servers). Пусто — без ограничений: GET /v1/models отдаёт
-- глобальный алиас (profiles.qwen.model_alias), запросы с любым именем
-- модели проходят. Непустой список: GET /v1/models по ключу клиента отдаёт
-- только его модели; POST /v1/chat/completions с чужим именем модели —
-- 400 со списком допустимых имён.
ALTER TABLE api_client ADD COLUMN allowed_models TEXT NOT NULL DEFAULT '';