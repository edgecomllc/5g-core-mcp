# Tracing (OpenTelemetry) in open5gs-mcp

**English** · [Русский](#трассировка-opentelemetry-в-open5gs-mcp)

Every MCP tool call leaves a **trace**: which steps ran, how long each took, and where an
error happened. Traces go to Jaeger and are viewed in the browser.

## Concepts

- **Trace**: everything that happened for one request. All its parts share a `trace_id`.
- **Span**: one step in a trace, with a name, start, duration, attributes, status (OK/ERROR) and parent.
- **Trace context**: the `trace_id` and parent span id that a client passes to the server
  (the `traceparent` header or `params._meta.traceparent`), so that the server's spans join **the client's** trace.

A trace of `open5gs_status`:

```
tools/call open5gs_status      60 ms   open5gs.up=12 open5gs.down=0   ← traceMCP (automatic)
 ├─ docker ps                  60 ms                                  ← step(ctx, "docker ps")
 ├─ check mongodb               0 ms   state=up                       ← component(ctx, c)
 └─ … 11 more checks
```

## What works automatically

Nothing to do for these:

| What | Where |
|---|---|
| A `tools/call <tool>` span for **every** call of any tool, including new ones | `traceMCP` in `tracing.go`, attached in `main.go` with `server.AddReceivingMiddleware(traceMCP)` |
| Attributes `mcp.method.name`, `gen_ai.tool.name`, `mcp.session.id` | `traceMCP` |
| A red span when the tool returns an error (`err` or `isError`) | `traceMCP` |
| Continuing the client's trace from `traceparent` (HTTP header or `_meta`) | `traceMCP` |
| Tracing off when `OTEL_EXPORTER_OTLP_ENDPOINT` is not set | `initTracing` |

A new tool registered with `mcp.AddTool(server, …)` shows up in Jaeger with its top span
without a single extra line of code.

## When the code has to change

Only when you need **steps inside** a tool, for example “which command is slow” or
“which step failed”. The logic itself does not change; three things are enough.

### 1. Pass `ctx` down the calls

The call's span lives in `ctx`. A function that needs steps must take it:

```go
// before
func listSubscribers() ([]Subscriber, error)

// after
func listSubscribers(ctx context.Context) ([]Subscriber, error)
```

The tool handler receives `ctx` as its first argument. Pass it on; creating
`context.Background()` instead breaks the link to the trace.

Run external commands with `exec.CommandContext(ctx, …)`, not `exec.Command(…)`, so they
stop if the client cancels the request.

### 2. Wrap a step in `step`

```go
_, end := step(ctx, "mongosh countDocuments")
out, err := exec.CommandContext(ctx, "docker", "exec", "mongodb", "mongosh", "open5gs", "--quiet", "--eval", js).Output()
end(err)
```

- `step(ctx, name)` opens a child span and returns an `end` function.
- `end(err)` closes it. If `err != nil`, the span turns red and the error text goes to its Logs.
- The span's duration is the time between `step` and `end`.

For sub-steps inside a step, use the returned `ctx`:

```go
sctx, end := step(ctx, "restore database")
err := loadDump(sctx)        // spans inside loadDump become children of "restore database"
end(err)
```

### 3. (Optional) Attributes and status

Add details to the current span:

```go
trace.SpanFromContext(ctx).SetAttributes(
	attribute.Int("subscribers.count", n),
	attribute.String("backup.file", name),
)
```

Mark a span red when there is no Go error but the result is a problem, for example when
the tool successfully reports “1 down”:

```go
if !out.AllUp {
	trace.SpanFromContext(ctx).SetStatus(codes.Error, out.Summary)
}
```

Record a result per list item:

```go
component(ctx, c)   // span "check <name>" with state/detail, red if not up
```

## Example: adding tracing to `open5gs_status`

The check logic did not change: only `ctx` and a few span lines were added.

### Without any change

`traceMCP` is already attached, so the unchanged code still gets the top span:

```
tools/call open5gs_status      60 ms
```

You see that the call happened and how long it took, but not what happened inside or which component failed.

### 1. `checkDocker`: take `ctx` and time `docker ps`

**Before:**

```go
func checkDocker() ([]Component, error) {
	out, err := exec.Command("docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	return dockerComponents(out, containers), nil
}
```

**After:**

```go
func checkDocker(ctx context.Context) ([]Component, error) {          // 1. takes ctx
	_, end := step(ctx, "docker ps")                                   // 2. a span for the command
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a",          // 3. CommandContext instead of Command
		"--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	end(err)                                                           // 4. close, red on error
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	comps := dockerComponents(out, containers)
	for _, c := range comps {
		component(ctx, c)                                              // 5. one span per component
	}
	return comps, nil
}
```

| Line | Why |
|---|---|
| `ctx context.Context` | the call's span arrives in `ctx`; new spans become its children |
| `step` … `end(err)` | a `docker ps` span with the command's real time; red if Docker is unavailable |
| `exec.CommandContext(ctx, …)` | the command stops if the client cancels the request |
| `component(ctx, c)` | a `check <name>` span with `state` and `detail`; red if the component is not `up` |

`dockerComponents` (parsing `docker ps` output) **did not change**. It takes no `ctx`:
`hostprobe.go` uses it too, and the spans are created one level up, in `checkDocker`.

### 2. `checkProcesses`: take `ctx` and mark components

**Before:**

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

**After:**

```go
func checkProcesses(ctx context.Context) ([]Component, error) {       // takes ctx
	var res []Component
	for _, nf := range nfs {
		…
		component(ctx, c)                                              // one span per component
		res = append(res, c)
	}
	return res, nil
}
```

### 3. `Status`: pass `ctx` on and record the result

**Before:**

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

**After:**

```go
func Status(ctx context.Context, req *mcp.CallToolRequest, in Input) (*mcp.CallToolResult, Output, error) {
	…
	case "processes":
		comps, err = checkProcesses(ctx)                               // ctx passed on
	case "docker":
		if socket == "" {
			comps, err = checkDocker(ctx)                              // ctx passed on
		} else {
			err = requestProbe(ctx, socket, http.MethodGet, "/v1/status", &comps)
		}
	…
	// the result goes on the call's span: red in Jaeger if anything is down
	span := trace.SpanFromContext(ctx)
	span.SetAttributes(attribute.Int("open5gs.up", out.Up), attribute.Int("open5gs.down", out.Down))
	if !out.AllUp {
		span.SetStatus(codes.Error, out.Summary)
	}
	return nil, out, nil
}
```

| What | Why |
|---|---|
| `checkProcesses(ctx)`, `checkDocker(ctx)` | pass the call's span down; otherwise the steps end up in a separate trace |
| `trace.SpanFromContext(ctx)` | get the `tools/call` span that `traceMCP` opened |
| `open5gs.up` / `open5gs.down` | the result is visible on the top span without expanding the tree |
| `SetStatus(codes.Error, …)` | when the AMF is down, the tool does **not** return an error, it reports “1 down”; `traceMCP` would not colour that span, so we do |

The `requestProbe` line (the host-agent path) was left as is: it already passes `ctx`.

### Result in Jaeger

Everything up:

```
tools/call open5gs_status      60 ms   open5gs.up=12 open5gs.down=0
 ├─ docker ps                  60 ms
 ├─ check mongodb               0 ms   state=up   detail="Up 6 days (healthy)"
 ├─ check amf                   0 ms   state=up
 └─ … 10 more checks
```

AMF stopped (`docker stop amf`):

```
tools/call open5gs_status   ✖  60 ms   open5gs.down=1  "… Не работают: amf"
 ├─ docker ps                  60 ms                       ← no error
 ├─ check amf               ✖   0 ms   state=down  detail="Exited (0) 30 seconds ago"
 └─ … 11 checks without errors
```

Docker unavailable:

```
tools/call open5gs_status   ✖  0.2 ms                       ← isError, coloured by traceMCP
 └─ docker ps               ✖  0.1 ms  exec: "docker": executable file not found in $PATH
```

## Rules

- No secrets in span attributes or names: tokens, subscribers' K/OPc, passwords, full IMSIs. Everyone with access to Jaeger sees the traces.
- A step is something that takes noticeable time or can fail: an external command, a database query, a network call. Do not wrap every line.
- Always close a span: `end(err)` after `step`, `defer span.End()` after `tracer.Start`. An unclosed span never reaches Jaeger.

## Turning it on and viewing traces

Start the server with tracing:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318   # where the server sends spans; empty turns tracing off
export OTEL_SERVICE_NAME=open5gs-mcp-<your-name>           # your own name, so your traces don't mix with others'
./open5gs-mcp -http 0.0.0.0:<port>
```

To avoid typing these every time, keep them in a file:

1. Create it once:
   ```bash
   cat > ~/.mcp.env <<'EOF'
   export OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318
   export OTEL_SERVICE_NAME=open5gs-mcp-<your-name>
   EOF
   chmod 600 ~/.mcp.env
   ```
2. Load it on every login:
   ```bash
   echo '[ -f ~/.mcp.env ] && . ~/.mcp.env' >> ~/.bashrc
   . ~/.mcp.env                       # apply now, without logging in again
   ```

Without tracing: `OTEL_EXPORTER_OTLP_ENDPOINT= ./open5gs-mcp -http 0.0.0.0:<port>`.

Viewing: `http://<server>:16686` → Service → **Find Traces**.

---

## Трассировка (OpenTelemetry) в open5gs-mcp

[English](#tracing-opentelemetry-in-open5gs-mcp) · **Русский**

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
