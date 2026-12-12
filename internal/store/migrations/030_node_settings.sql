-- 030_node_settings: настройки «Подключиться снаружи» узла (v0.3.11).
-- connect_user — под каким пользователем владелец делает ssh на host
-- (пусто = os_user узла, без sudo); tmux_bin — путь к tmux в команде
-- подключения (пусто = значение, которое сообщает сам узел). Настройки
-- хранятся в координаторе per-узел (host, os_user) и настраиваются в вебе
-- на странице узла; командой подключения управляет клиент, узел их не видит.
CREATE TABLE IF NOT EXISTS node_settings (
  host         TEXT NOT NULL,
  os_user      TEXT NOT NULL DEFAULT '',
  connect_user TEXT NOT NULL DEFAULT '',
  tmux_bin     TEXT NOT NULL DEFAULT '',
  updated_at   TEXT NOT NULL,
  PRIMARY KEY (host, os_user)
);
