// Команда «Подключиться снаружи» (v0.3.8 задачи 1a/3):
//   ssh -t <os_user>@<host> "<tmux_bin> -L <socket> attach -t '<session>'"
// Работает в bash и PowerShell 5.1 (двойные кавычки — внешний аргумент ssh,
// одинарные — для удалённой оболочки). Имя сессии single-quoted с экранированием
// '\'' (POSIX). Multi-window/panel: attach -t '<session>:<window>.<pane>'.
export function buildConnectCmd(opts) {
  const { host, os_user, tmux_bin, socket, session, window, pane_index } = opts;
  if (!host || !session) return '';
  const user = os_user ? os_user + '@' : '';
  const bin = tmux_bin || 'tmux';
  // Имя сессии в одинарных кавычках; одиночные кавычки внутри → '\''.
  const esc = session.replace(/'/g, "'\\''");
  let target = "'" + esc + "'";
  if (window || pane_index !== undefined) {
    target = "'" + esc + ':' + (window || 0) + '.' + (pane_index || 0) + "'";
  }
  let inner = bin;
  if (socket) inner += ' -L ' + socket;
  inner += ' attach -t ' + target;
  return 'ssh -t ' + user + host + ' "' + inner + '"';
}
