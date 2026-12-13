// Команда «Подключиться снаружи» (v0.3.8 задачи 1a/3; v0.3.11 — connect_user;
// v0.3.12 — флаг -u: кириллица видна даже без LANG/LC_* в окружении ssh):
//   без sudo:  ssh -t <os_user>@<host> "<tmux_bin> -L <socket> -u attach -t '<session>'"
//   со sudo:   ssh -t <connect_user>@<host> "sudo -u <os_user> <tmux_bin> -L <socket> -u attach -t '<session>'"
// connect_user — под каким пользователем владелец делает ssh на host
// (настройка узла в вебе); если задан и != os_user — ssh под ним, затем
// sudo -u os_user. Работает в bash и PowerShell 5.1 (двойные кавычки — внешний
// аргумент ssh, одинарные — для удалённой оболочки). Имя сессии single-quoted
// с экранированием '\'' (POSIX). Multi-window/panel: attach -t '<session>:<window>.<pane>'.
import { actions } from './store.js';
import { T } from './i18n/index.js';

export function buildConnectCmd(opts) {
  const { host, os_user, connect_user, tmux_bin, socket, session, window, pane_index } = opts;
  if (!host || !session) return '';
  // v0.3.11: sudo-ветка, если connect_user задан и отличается от os_user.
  const sudo = !!connect_user && connect_user !== os_user;
  const sshUser = sudo ? connect_user : os_user;
  const user = sshUser ? sshUser + '@' : '';
  const bin = tmux_bin || 'tmux';
  // Имя сессии в одинарных кавычках; одиночные кавычки внутри → '\''.
  // split/join вместо replace(/'/g, …): мини-токенизатор lintweb не понимает
  // regex-литералы — кавычка внутри /'/g сбивала паритет кавычек, и R2
  // считала кириллицу ниже по файлу «внутри строки» (в0.3.22).
  const esc = session.split("'").join("'\\''");
  let target = "'" + esc + "'";
  if (window || pane_index !== undefined) {
    target = "'" + esc + ':' + (window || 0) + '.' + (pane_index || 0) + "'";
  }
  let inner = sudo ? 'sudo -u ' + os_user + ' ' + bin : bin;
  if (socket) inner += ' -L ' + socket;
  inner += ' -u';
  inner += ' attach -t ' + target;
  return 'ssh -t ' + user + host + ' "' + inner + '"';
}

// sessionConnectCmd — команда «Подключиться снаружи» для сессии из store
// (панель + настройки узла); пусто, если панели ещё нет (сессия без tmux-
// панели: API-сессия, запуск до spawn). Общий для карточки сессии и кнопок-
// вилок в строках списков (владелец 2026-12-09).
export function sessionConnectCmd(store, sess) {
  if (!store || !sess) return '';
  const pane = (store.panes || {})[sess.sid] || {};
  const node = (store.nodes || []).find((n) => n.node_id === sess.node_id);
  // v0.3.38: сразу после создания панель узла ещё не отчиталась о tmux-имени
  // и сокете (придёт следующим сканом узла) — фолбэк на имя из записи сессии
  // (spawn пишет его) и сокет узла (первый в списке = spawn-сокет; узлы без
  // tmux_sockets своих панелей не видят вовсе). Снимок панели главнее.
  const tmuxName = pane.tmux_session || sess.tmux_session || '';
  if (!sess.host || !tmuxName) return '';
  const socket = pane.socket ||
    (node && node.sockets && node.sockets.length ? node.sockets[0] : '');
  return buildConnectCmd({
    host: sess.host,
    os_user: sess.os_user || '',
    connect_user: node ? node.connect_user : '',
    tmux_bin: node ? node.tmux_bin : '',
    socket,
    session: tmuxName,
  });
}

// copyConnectCmd — скопировать команду подключения и показать тост
// (кнопка-вилка в строках списков; при недоступном clipboard — тишина,
// как в карточке сессии).
export function copyConnectCmd(cmd, label) {
  if (!cmd) return;
  navigator.clipboard.writeText(cmd)
    .then(() => actions.addToast({ kind: 'success', text: label + ': ' + T.terminal.copied }))
    .catch(() => { /* clipboard недоступен (не-secure context) */ });
}
