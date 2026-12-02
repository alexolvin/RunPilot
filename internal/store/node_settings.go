package store

// Настройки «Подключиться снаружи» узла (v0.3.11). Команда подключения
// собирается в вебе (client-side): координатор хранит per-узел connect_user
// (под каким пользователем владелец делает ssh на host; пусто = os_user узла,
// без sudo) и tmux_bin (путь к tmux в команде; пусто = значение узла). Узел
// эти настройки не видит — они влияют только на строку команды подключения.

import (
	"database/sql"
	"time"
)

// NodeSettings — настройки подключения снаружи узла (host, os_user).
type NodeSettings struct {
	Host        string
	OsUser      string
	ConnectUser string // под каким пользователем ssh (пусто = os_user)
	TmuxBin     string // путь к tmux (пусто = значение узла)
	UpdatedAt   time.Time
}

// GetNodeSettings — настройки по (host, os_user) (ErrNotFound, если не заданы).
func (s *Store) GetNodeSettings(host, osUser string) (NodeSettings, error) {
	var ns NodeSettings
	var updated string
	err := s.db.QueryRow(`SELECT connect_user, tmux_bin, updated_at
		FROM node_settings WHERE host = ? AND os_user = ?`, host, osUser).
		Scan(&ns.ConnectUser, &ns.TmuxBin, &updated)
	if err != nil {
		if err == sql.ErrNoRows {
			return NodeSettings{}, ErrNotFound
		}
		return NodeSettings{}, err
	}
	ns.Host = host
	ns.OsUser = osUser
	ns.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return ns, nil
}

// NodeSetting — лёгкий доступ для /state: (connect_user, tmux_bin) узла;
// пусто, если настройки не заданы.
func (s *Store) NodeSetting(host, osUser string) (connectUser, tmuxBin string, err error) {
	err = s.db.QueryRow(`SELECT connect_user, tmux_bin FROM node_settings
		WHERE host = ? AND os_user = ?`, host, osUser).
		Scan(&connectUser, &tmuxBin)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	return
}

// SetNodeSettings — upsert настроек узла (host, os_user).
func (s *Store) SetNodeSettings(ns NodeSettings, at time.Time) error {
	return s.DoWrite(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_settings
			(host, os_user, connect_user, tmux_bin, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(host, os_user) DO UPDATE SET
			  connect_user = excluded.connect_user,
			  tmux_bin     = excluded.tmux_bin,
			  updated_at   = excluded.updated_at`,
			ns.Host, ns.OsUser, ns.ConnectUser, ns.TmuxBin, ts(at))
		return err
	})
}
