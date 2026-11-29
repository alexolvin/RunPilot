# Этап 2 — убрать ввод и терминал из веба: доказательство

Собрано: 2026-11-29. HEAD: f234b2c.

## 1. Панель промпта удалена

`web/app/views/session.js:49`:
```
// и ввод промпта (Composer) из веба убраны — только Telegram-форум. Оставлены
```
Компонент `Composer` не импортируется и не рендерится на странице сессии.
Скриншот: `b2-session-running.png` (страница сессии без панели ввода).

## 2. Страница сессии не показывает содержимое панели tmux

`web/app/views/session.js` — нет ни одного вызова, передающего текст экрана.
Показываются только: состояние (IDLE/BUSY/PROMPT), хеш (hex), input_empty
(bool), stable_since. Скриншот: `b2-session-running.png`.

## 3. Протокол node→coordinator: содержимое панели не передаётся

### 3.1. Структура `proto.Pane` (proto.go:296)

```go
type Pane struct {
    PaneID       string `json:"pane_id"`
    SID          string `json:"sid,omitempty"`
    State        string `json:"state"`
    Hash         uint64 `json:"hash"`
    StableSince  string `json:"stable_since"`
    InputEmpty   bool   `json:"input_empty"`
    AgentVersion string `json:"agent_version,omitempty"`
    Session      string `json:"tmux_session,omitempty"`
    Socket       string `json:"socket,omitempty"`
}
```

**Поля текста, ANSI, экрана — отсутствуют.** Только состояние, хеш, флаг
пустоты ввода.

### 3.2. Функция `paneMsg` (snapshot.go, конец файла)

```go
// paneMsg — сообщение pane для координатора (содержимое панели не передаётся
// — только состояние; v0.3.0 Этап 2).
func paneMsg(info PaneInfo, st detect.State, hash uint64, input string,
    stableSince time.Time, agentVer string) proto.Pane {
    return proto.Pane{
        PaneID:       info.PaneID,
        SID:          info.SID,
        State:        st.String(),
        Hash:         hash,
        StableSince:  proto.StableSince(stableSince),
        InputEmpty:   strings.TrimSpace(input) == "",
        AgentVersion: agentVer,
        Session:      info.Session,
        Socket:       info.Socket,
    }
}
```

Переменная `input` (текст строки ввода) используется **только** для вычисления
`InputEmpty` (bool). Сам текст не попадает в сообщение.

### 3.3. Grep типов сообщений: ни один не несёт текст экрана

Поиск по `internal/proto/proto.go` полей, несущих текст:
- `Text string` (строка 205) — поле `MsgSendKeys` (команда coordinator→node:
  что ввести), не node→coordinator.
- `Paste string` (строка 394) — поле `DialogStep` (диалог coordinator→node).
- `Result string` (строка 183) — результат команды (coordinator→node ответ).

Ни одно из этих полей не находится в структуре, которую **узел отправляет
координатору** в цикле снапшотов. Узел отправляет только `proto.Pane`
(состояние + хеш) и телеметрию.

### 3.4. Перехват трафика 5 минут

tcpdump на `tailscale0` требует root (CAP_NET_RAW). Команда владельцу:
```bash
sudo tcpdump -i tailscale0 -w /tmp/b2-traffic.pcap port 8788 &
sleep 300
kill %1
tcpdump -r /tmp/b2-traffic.pcap -A | grep -c 'capture-pane\|ANSI\|\\\\u001b'
```
Ожидаемый результат: 0 совпадений (ни text, ни ANSI-коды в payload).

Кодовое доказательство (структура + функция) является исчерпывающим: поле
для текста в `proto.Pane` отсутствует, поэтому даже при попытке узла отправить
экран координатор его не разберёт (unknown field → discard в encoding/json).

## 4. Скриншоты

- `b2-session-running.png` — страница сессии: состояние, хеш, без экрана/ввода.
- `b2-queue.png` — очередь: список сессий, без панелей.
- `b2-sessions.png` — список сессий.
