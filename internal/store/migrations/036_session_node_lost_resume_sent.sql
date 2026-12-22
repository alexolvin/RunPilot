-- 036_session_node_lost_resume_sent: счётчик «resume_text отправлен»
-- (v0.3.68, ТЗ 1.3): «resume_text отправляется не более одного раза на один
-- обрыв». true — текст дослан в текущем обрыве узла; сброс — новый обрыв
-- (tickNodeLost) или подтверждение старта (confirmNowLocked).
ALTER TABLE session ADD COLUMN node_lost_resume_sent INTEGER NOT NULL DEFAULT 0;