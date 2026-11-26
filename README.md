# niit-2571

## Токены доступа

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

ID - первые 8 символов хэша токены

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




## Трассировка (OpenTelemetry) в open5gs-mcp

Каждый вызов инструмента MCP оставляет **трассу**: какие шаги выполнялись, сколько длился каждый отдельный шаг и где произошла ошибка. Трассы отправляются в Jaeger и смотрятся в браузере.

### Основные понятия

- **Трасса** — всё, что произошло при одном запросе. У всех её частей общий id: `trace_id`.
- **Спан** — один шаг внутри трассы: имя, начало, длительность, атрибуты, статус (OK/ERROR) и родитель.
- **Trace context** — `trace_id` и id родительского спана, которые клиент передаёт серверу (заголовок `traceparent` или `params._meta.traceparent`), чтобы спаны сервера встали в **его** трассу.

Пример трассы `open5gs_status`:

```
tools/call open5gs_status      60 мс   open5gs.up=12 open5gs.down=0   ← traceMCP (автоматически)
 ├─ docker ps                  60 мс                                  ← step(ctx, "docker ps")
 ├─ check mongodb               0 мс   state=up                       ← component(ctx, c)
 └─ … ещё 11 check
```

### Что работает автоматически

Делать для этого ничего не нужно:

| Что | Где реализовано |
|---|---|
| Спан `tools/call <инструмент>` на **каждый** вызов любого инструмента, в том числе нового | `traceMCP` в `tracing.go`, подключён в `main.go` через `server.AddReceivingMiddleware(traceMCP)` |
| Атрибуты `mcp.method.name`, `gen_ai.tool.name`, `mcp.session.id` | `traceMCP` |
| Красный спан, если инструмент вернул ошибку (`err` или `isError`) | `traceMCP` |
| Продолжение трассы клиента по `traceparent` (HTTP-заголовок или `_meta`) | `traceMCP` |
| Выключение трассировки, если не задан `OTEL_EXPORTER_OTLP_ENDPOINT` | `initTracing` |

Новый инструмент, зарегистрированный через `mcp.AddTool(server, …)`, сразу появляется в Jaeger с верхним спаном, без единой строки кода.

### Когда нужно менять код

Только если нужны **шаги внутри** инструмента, например «какая команда тормозит» или «на каком шаге упало». Переписывать логику при этом не нужно, достаточно трёх вещей.

#### 1. Передать `ctx` вниз по вызовам

Спан вызова лежит в `ctx`. Функция, внутри которой нужны шаги, должна его принимать:

```go
// было
func listSubscribers() ([]Subscriber, error)

// стало
func listSubscribers(ctx context.Context) ([]Subscriber, error)
```

Обработчик инструмента получает `ctx` первым аргументом. Его нужно передавать дальше, а не создавать `context.Background()`, иначе связь с трассой потеряется.

Внешние команды запускайте через `exec.CommandContext(ctx, …)`, а не `exec.Command(…)`: тогда команда прервётся, если клиент отменит запрос.

#### 2. Обернуть шаг в `step`

```go
_, end := step(ctx, "mongosh countDocuments")
out, err := exec.CommandContext(ctx, "docker", "exec", "mongodb", "mongosh", "open5gs", "--quiet", "--eval", js).Output()
end(err)
```

- `step(ctx, имя)` открывает дочерний спан и возвращает функцию `end`.
- `end(err)` закрывает его. Если `err != nil`, спан становится красным, а текст ошибки попадает в Logs.
- Длительность спана — время между `step` и `end`.

Если внутри шага есть свои подшаги, используйте возвращённый `ctx`:

```go
sctx, end := step(ctx, "restore database")
err := loadDump(sctx)        // спаны внутри loadDump станут потомками "restore database"
end(err)
```

#### 3. (По желанию) Атрибуты и статус

Добавить подробности к текущему спану:

```go
trace.SpanFromContext(ctx).SetAttributes(
	attribute.Int("subscribers.count", n),
	attribute.String("backup.file", name),
)
```

Пометить спан красным, когда это не ошибка Go, но проблема по смыслу. Например, инструмент успешно сообщает «1 down»:

```go
if !out.AllUp {
	trace.SpanFromContext(ctx).SetStatus(codes.Error, out.Summary)
}
```

Отметить результат по элементу списка без отдельной работы:

```go
component(ctx, c)   // спан "check <имя>", state/detail, красный если не up
```

### Пример: как трассировка добавлена в `open5gs_status` (до и после)

Наглядный пример на уже существующем инструменте. Логика проверки не менялась: добавлен только `ctx` и несколько строк со спанами.

#### Что было бы без единой правки

Middleware `traceMCP` уже подключён, поэтому даже исходный код без изменений даёт верхний спан:

```
tools/call open5gs_status      60 мс
```

Видно, что вызов был и сколько он длился, но не видно, что происходило внутри и какой компонент упал.

#### 1. `checkDocker`: передать `ctx` и замерить `docker ps`

**До:**

```go
func checkDocker() ([]Component, error) {
	out, err := exec.Command("docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	return dockerComponents(out, containers), nil
}
```

**После:**

```go
func checkDocker(ctx context.Context) ([]Component, error) {          // 1. принимает ctx
	_, end := step(ctx, "docker ps")                                   // 2. спан на команду
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a",          // 3. CommandContext вместо Command
		"--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	end(err)                                                           // 4. закрыть, красный при ошибке
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	comps := dockerComponents(out, containers)
	for _, c := range comps {
		component(ctx, c)                                              // 5. отметка по каждому компоненту
	}
	return comps, nil
}
```

| Строка | Зачем |
|---|---|
| `ctx context.Context` | через `ctx` приходит спан вызова, новые спаны станут его потомками |
| `step` … `end(err)` | спан `docker ps` с реальным временем команды; если Docker недоступен, спан красный |
| `exec.CommandContext(ctx, …)` | команда прервётся, если клиент отменит запрос |
| `component(ctx, c)` | спан `check <имя>` с `state` и `detail`; красный, если компонент не `up` |

`dockerComponents` (разбор вывода `docker ps`) **не менялась**. Это обычная функция без `ctx`: её использует и `hostprobe.go`, а спаны создаются уровнем выше, в `checkDocker`.

#### 2. `checkProcesses`: передать `ctx` и отметить компоненты

**До:**

```go
func checkProcesses() ([]Component, error) {
	var res []Component
	for _, nf := range nfs {
		…
		res = append(res, c)
	}
	return res, nil
}
```

**После:**

```go
func checkProcesses(ctx context.Context) ([]Component, error) {       // принимает ctx
	var res []Component
	for _, nf := range nfs {
		…
		component(ctx, c)                                              // отметка по компоненту
		res = append(res, c)
	}
	return res, nil
}
```

#### 3. `Status`: передать `ctx` дальше и записать итог

**До:**

```go
func Status(ctx context.Context, req *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, Output, error) {
	…
	case "processes":
		comps, err = checkProcesses()
	case "docker":
		if socket == "" {
			comps, err = checkDocker()
		} else {
			err = requestProbe(ctx, socket, http.MethodGet, "/v1/status", &comps)
		}
	…
	return nil, out, nil
}
```

**После:**

```go
func Status(ctx context.Context, req *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, Output, error) {
	…
	case "processes":
		comps, err = checkProcesses(ctx)                               // ctx дальше
	case "docker":
		if socket == "" {
			comps, err = checkDocker(ctx)                              // ctx дальше
		} else {
			err = requestProbe(ctx, socket, http.MethodGet, "/v1/status", &comps)
		}
	…
	// итог проверки — в спан вызова: в Jaeger он красный, если что-то down
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Int("open5gs.up", out.Up), attribute.Int("open5gs.down", out.Down))
	if !out.AllUp {
		span.SetStatus(codes.Error, out.Summary)
	}
	return nil, out, nil
}
```

| Что | Зачем |
|---|---|
| `checkProcesses(ctx)`, `checkDocker(ctx)` | передать спан вызова вниз, иначе шаги окажутся в отдельной трассе |
| `trace.SpanFromContext(ctx)` | достать спан `tools/call`, который открыл `traceMCP` |
| `open5gs.up` / `open5gs.down` | итог видно сразу на верхнем спане, не раскрывая дерево |
| `SetStatus(codes.Error, …)` | когда AMF лежит, инструмент **не** возвращает ошибку, а честно сообщает «1 down»; `traceMCP` такой спан не покрасит, поэтому красим сами |

Строку с `requestProbe` (путь через host probe) мы не трогали: там `ctx` уже передаётся.

#### Что получилось в Jaeger

Всё работает:

```
tools/call open5gs_status      60 мс   open5gs.up=12 open5gs.down=0
 ├─ docker ps                  60 мс
 ├─ check mongodb               0 мс   state=up   detail="Up 6 days (healthy)"
 ├─ check amf                   0 мс   state=up
 └─ … ещё 10 check
```

Упал AMF (`docker stop amf`):

```
tools/call open5gs_status   ✖  60 мс   open5gs.down=1  «… Не работают: amf»
 ├─ docker ps                  60 мс                       ← без ошибки
 ├─ check amf               ✖   0 мс   state=down  detail="Exited (0) 30 seconds ago"
 └─ … 11 check без ошибок
```

Docker недоступен:

```
tools/call open5gs_status   ✖  0,2 мс                       ← isError, покрасил traceMCP
 └─ docker ps               ✖  0,1 мс  exec: "docker": executable file not found in $PATH
```

### Правила

- Никаких секретов в атрибутах и именах спанов: токены, K/OPc абонентов, пароли, полные IMSI. Трассы видят все, у кого есть доступ к Jaeger.
- Шаг - то, что занимает заметное время или может упасть: внешняя команда, запрос к БД, сетевой вызов. Не нужно оборачивать каждую строку.
- Всегда закрывайте спан: `end(err)` после `step`, `defer span.End()` после `tracer.Start`. Незакрытый спан не попадёт в Jaeger.

### Включение и просмотр

Запуск сервера с трассировкой:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 # куда сервер отправляет спаны; пусто — трассировка выключена
export OTEL_SERVICE_NAME=open5gs-mcp-<ваше-имя>    # своё имя, чтобы не путать трассы с чужими
./open5gs-mcp -http 0.0.0.0:<порт>
```
Для удобства переменные OTEL_EXPORTER_OTLP_ENDPOINT и OTEL_SERVICE_NAME можно вывести в локальные, чтобы не прописывать их каждый раз:

1. Создать файл с настройками (один раз):

```bash
   cat > ~/.mcp.env <<'EOF'
   export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318   # куда сервер отправляет спаны (Jaeger, OTLP/HTTP)
   export OTEL_SERVICE_NAME=open5gs-mcp-<ваше-имя>           # имя сервиса в Jaeger
   EOF
   chmod 600 ~/.mcp.env
```

2. Подключать его при каждом входе на сервер:

```bash
   echo '[ -f ~/.mcp.env ] && . ~/.mcp.env' >> ~/.bashrc
   . ~/.mcp.env                       # применить сразу, без перезахода
```

Без трассировки: `OTEL_EXPORTER_OTLP_ENDPOINT= ./open5gs-mcp -http 0.0.0.0:<порт>`.

Просмотр: `http://<сервер>:16686` → Service → **Find Traces**.
