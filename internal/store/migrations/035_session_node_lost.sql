-- 035_session_node_lost: прежнее состояние сессии при обрыве узла
-- (v0.3.68, ТЗ 1.2). При переходе в HOLD(NODE_LOST) пишется состояние,
-- которое сессия имела до обрыва (IDLE/QUEUED/DISPATCHING/RUNNING/
-- DETACHED) — переживает рестарт координатора; по нему сессия
-- возвращается в прежнее состояние при возврате узла (ТЗ 1.3).
-- Пусто = не сохранялось (до миграции или сессия не теряла узел).
ALTER TABLE session ADD COLUMN node_lost_prev_state TEXT NOT NULL DEFAULT '';