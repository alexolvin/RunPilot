// Команда «Подключиться снаружи» (v0.3.8 задачи 1a/3; v0.3.11 — connect_user):
//   без sudo:  ssh -t <os_user>@<host> "<tmux_bin> -L <socket> attach -t '<session>'"
//   со sudo:   ssh -t <connect_user>@<host> "sudo -u <os_user> <tmux_bin> -L <socket> attach -t '<session>'"
// connect_user — под каким пользователем владелец делает ssh на host
// (настройка узла в вебе); если задан и != os_user — ssh под ним, затем
// sudo -u os_user. Работает в bash и PowerShell 5.1 (двойные кавычки — внешний
// аргумент ssh, одинарные — для удалённой оболочки). Имя сессии single-quoted
// с экранированием '\'' (POSIX). Multi-window/panel: attach -t '<session>:<window>.<pane>'.
export function buildConnectCmd(opts) {
  const { host, os_user, connect_user, tmux_bin, socket, session, window, pane_index } = opts;
  if (!host || !session) return '';
  // v0.3.11: sudo-ветка, если connect_user задан и отличается от os_user.
  const sudo = !!connect_user && connect_user !== os_user;
  const sshUser = sudo ? connect_user : os_user;
  const user = sshUser ? sshUser + '@' : '';
  const bin = tmux_bin || 'tmux';
  // Имя сессии в одинарных кавычках; одиночные кавычки внутри → '\''.
  const esc = session.replace(/'/g, "'\\''");
  let target = "'" + esc + "'";
  if (window || pane_index !== undefined) {
    target = "'" + esc + ':' + (window || 0) + '.' + (pane_index || 0) + "'";
  }
  let inner = sudo ? 'sudo -u ' + os_user + ' ' + bin : bin;
  if (socket) inner += ' -L ' + socket;
  inner += ' attach -t ' + target;
  return 'ssh -t ' + user + host + ' "' + inner + '"';
}
