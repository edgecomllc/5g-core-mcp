# Access tokens

**English** · [Русский](#токены-доступа)

Access to the MCP server is protected by tokens. Every client gets **its own** token,
which can be revoked at any time without affecting anyone else.

## How it works

```
 administrator (SSH on the server)              client (opencode, curl)
            │                                          │
  open5gs-mcp token create <name>                      │
            │                                          │
            ├── prints the token ONCE ────────────────►│ stores it
            │                                          │
            ▼                                          │ Authorization: Bearer <token>
  ~/.open5gs-mcp/tokens.json  ◄── read by the server ──┤
  (SHA-256 hashes only)           on every request     ▼
                                                 200 allowed / 401 denied
```

- The server stores **only the hash** of a token. The token itself is shown once, when it is issued, and cannot be recovered.
- The token file is read on **every request**: issuing and revoking take effect immediately, without a restart.
- Tokens are managed only with commands on the server. A token cannot be issued through MCP.
- All valid tokens currently have the same rights: access to every tool. Per-token roles are on the roadmap.
- Tokens are checked only in HTTP mode (`-http`). In stdio mode the client starts the server itself and no token is needed; this mode is for administrators and developers.

## Commands

Run them in the directory with the `open5gs-mcp` binary.

| Command | What it does |
|---|---|
| `./open5gs-mcp token create <name>` | issue a token without expiry |
| `./open5gs-mcp token create <name> 30d` | issue a token valid for 30 days (`12h`, `90m` also work) |
| `./open5gs-mcp token list` | list tokens and their status |
| `./open5gs-mcp token revoke <name>` | revoke by name |
| `./open5gs-mcp token revoke <id>` | revoke by id (the first 8 characters of the hash) |

Example:

```
$ ./open5gs-mcp token create daniil-mac 30d
Токен для daniil-mac (id b21d8f84). Показывается один раз — сохраните его:
mcp_…

$ ./open5gs-mcp token list
ID        NAME        CREATED                    EXPIRES                    STATUS
b21d8f84  daniil-mac  2026-11-23T13:37:32+03:00  2026-12-23T13:37:32+03:00  active
```

The server's messages are in Russian. The first line reads *“Token for daniil-mac (id b21d8f84). Shown once, save it:”*.

Statuses: `active` is valid, `expired` is past its expiry, `revoked` was revoked.
Records are never deleted, so the list shows who got access and when.

## Give access to a new member

1. The administrator, on the server:
   ```bash
   ./open5gs-mcp token create <member-name> 30d
   ```
2. Hand the token to the member privately.
3. The member stores it, for example in `~/.zshrc`:
   ```bash
   export MCP_TOKEN=mcp_…
   ```
   To replace an existing line on macOS:
   ```bash
   sed -i '' 's|^export MCP_TOKEN=.*|export MCP_TOKEN=YOUR_TOKEN|' ~/.zshrc
   ```
4. `opencode.json` takes the header from the variable:
   ```json
   "headers": { "Authorization": "Bearer {env:MCP_TOKEN}" }
   ```
5. Run `source ~/.zshrc` and start opencode **in the same terminal**. opencode reads the token and connects to MCP only at start-up.

## Revoke access

If a laptop is lost, a member leaves the project, or a token was exposed:

```bash
./open5gs-mcp token revoke <name>
```

The next request with that token gets `401`. No restart is needed.

## Replace a token (rotation)

A name can have only one active token, so revoke first, then issue:

```bash
./open5gs-mcp token revoke <name>
./open5gs-mcp token create <name> 30d
```

Put the new token in the client's `~/.zshrc` and restart opencode.

## Server log

Only the administrator sees why a request was denied. The client always gets a plain `401`.

```
подключение: daniil-mac с 10.1.19.31:52144
подключение: MCP_TOKEN с 127.0.0.1:43916
отказ 10.1.19.31:52160: неизвестный токен
отказ 10.1.19.31:52171: токен b21d8f84 (daniil-mac): revoked
отказ 127.0.0.1:43960: токен cd56a38f (short): expired
```

`подключение` means *connection* (logged once per session), `отказ` means *denied*,
`неизвестный токен` means *unknown token*. `MCP_TOKEN` is the fallback token from the server's environment.

## Where things are

| What | Where |
|---|---|
| Token hashes and metadata | `~/.open5gs-mcp/tokens.json` in the home directory of the user running the server (mode `600`) |
| Client token | on the client, for example in `~/.zshrc` (`MCP_TOKEN`) |

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `token list` is empty although tokens were issued | the command ran as another user or with `sudo` | run it as the server's user, without `sudo` |
| `у "<name>" уже есть действующий токен` (*already has an active token*) | the name already has a token | `token revoke <name>`, then `create` |
| `неизвестный токен` (*unknown token*) for your own client | the client has an old token, or opencode started before `source ~/.zshrc` | update `MCP_TOKEN`, restart opencode |

## Rules

- One token per client. A shared token makes revocation pointless.
- Never send tokens in chats, commit them to git or show them in screenshots.
- Set an expiry for temporary access (`30d`, `12h`).
- Revoke an exposed token at once and issue a new one.

---

## Токены доступа

[English](#access-tokens) · **Русский**

Доступ к MCP-серверу защищён токенами. Каждый клиент получает **свой** токен. Его можно отозвать в любой момент, не затрагивая остальных.

### Как это устроено

```
 администратор (SSH-подключение на сервер)      клиент (opencode, curl)
            │                                          │
  open5gs-mcp token create <имя>                       │
            │                                          │
            ├── печатает токен ОДИН раз ──────────────►│ сохраняет у себя
            │                                          │
            ▼                                          │ Authorization: Bearer <токен>
  ~/.open5gs-mcp/tokens.json  ◄── сервер читает ───────┤
  (только SHA-256 хеши)          на каждый запрос      ▼
                                                 200 — пустили / 401 — отказ
```

- Сервер хранит **только хеш** токена. Сам токен показывается один раз при выпуске, восстановить его нельзя.
- Файл токенов читается на **каждый запрос**: выпуск и отзыв действуют сразу, без перезапуска сервера.
- Токенами управляют только командами на сервере. Выпустить токен через MCP нельзя.
- Токены пока не различаются по правам: любой действующий токен даёт доступ ко всем инструментам (RBAC предусмотрен позже).
- Проверка токенов работает только в HTTP-режиме (`-http`). В режиме stdio клиент сам запускает сервер, и токен не нужен. Данный режим свойственен только администраторам, разработчикам.

### Команды

Выполнение команд происходит в директории с бинарником open5gs-mcp

| Команда | Что делает |
|---|---|
| `./open5gs-mcp token create <имя>` | выпустить бессрочный токен |
| `./open5gs-mcp token create <имя> 30d` | выпустить токен на 30 дней (ограничиваем токен по времени) |
| `./open5gs-mcp token list` | список токенов со статусами |
| `./open5gs-mcp token revoke <имя>` | отозвать по имени |
| `./open5gs-mcp token revoke <id>` | отозвать по id (первые 8 символов хеша) |

Пример:

```
$ ./open5gs-mcp token create daniil-mac 30d
Токен для daniil-mac (id b21d8f84). Показывается один раз — сохраните его:
mcp_…

$ ./open5gs-mcp token list
ID        NAME        CREATED                    EXPIRES                    STATUS
b21d8f84  daniil-mac  2026-11-23T13:37:32+03:00  2026-12-23T13:37:32+03:00  active
```

ID - первые 8 символов хэша токена

Статусы: `active` — действует, `expired` — истёк срок, `revoked` — отозван. Записи не удаляются, поэтому в списке видно, кому и когда выдавали доступ.

### Выдать доступ новому участнику

1. Администратор на сервере:
```bash
   ./open5gs-mcp token create <имя-участника> 30d
```
2. Передать токен участнику лично, чтобы другие пользователи не видели его.
3. Участник сохраняет токен у себя, например в `~/.zshrc`:
```bash
   export MCP_TOKEN=mcp_…
```
Пример на Mac:
```bash
  sed -i '' 's|^export MCP_TOKEN=.*|export MCP_TOKEN=ВАШ_ТОКЕН|' ~/.zshrc
  source ~/.zshrc
```
4. В `opencode.json` заголовок берётся из переменной:
```json
   "headers": { "Authorization": "Bearer {env:MCP_TOKEN}" }
```
5. Выполнить `source ~/.zshrc` и запустить opencode **в том же окне** терминала. opencode читает токен и подключается к MCP только при старте.

### Отозвать доступ

Если ноутбук потерян, участник ушёл из проекта или токен случайно засветился:

```bash
./open5gs-mcp token revoke <имя>
```

Следующий же запрос с этим токеном получит `401`. Перезапускать сервер не нужно.

### Заменить токен (ротация)

У одного имени может быть только один действующий токен, поэтому сначала отзыв, потом выпуск:

```bash
./open5gs-mcp token revoke <имя>
./open5gs-mcp token create <имя> 30d
```

Новый токен вписывается в `~/.zshrc` клиента, после чего opencode перезапускается.

### Лог сервера

Причину отказа видит только администратор в логе сервера. Клиент всегда получает просто `401`:

```
подключение: daniil-mac с 10.1.19.31:52144
подключение: MCP_TOKEN с 127.0.0.1:43916
отказ 10.1.19.31:52160: неизвестный токен
отказ 10.1.19.31:52171: токен b21d8f84 (daniil-mac): revoked
отказ 127.0.0.1:43960: токен cd56a38f (short): expired
```

### Где что лежит

| Что | Где |
|---|---|
| Хеши и сведения о токенах | `~/.open5gs-mcp/tokens.json` в домашней папке пользователя, от которого запущен сервер (права `600`) |
| Токен клиента | у клиента, например в `~/.zshrc` (`MCP_TOKEN`) |

### Частые проблемы

| Симптом | Причина | Что сделать |
|---|---|---|
| `token list` пустой, хотя токены выпускали | команда запущена от другого пользователя или через `sudo` | выполнять от пользователя сервера, без `sudo` |
| `у "<имя>" уже есть действующий токен` | у имени уже есть токен | `token revoke <имя>`, затем `create` |
| в логе `неизвестный токен` для своего клиента | у клиента старый токен или opencode запущен до `source ~/.zshrc` | обновить `MCP_TOKEN`, перезапустить opencode |

### Правила

- Один токен на одного клиента. Общий токен на всех лишает смысла отзыв.
- Токены не пересылать в чатах, не коммитить в git и не показывать на скриншотах.
- Для временного доступа ставить срок (`30d`, `12h`).
- Засветившийся токен сразу отзывать и выпускать новый.


