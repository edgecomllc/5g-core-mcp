# niit-2571 · 5G Core + MCP

Лабораторное 5G-ядро (Open5GS) и MCP-сервер `open5gs-mcp`, через который ИИ-агент
(opencode, Cursor и др.) проверяет состояние ядра, управляет абонентами и разбирает,
что происходило с конкретным абонентом — по логам сетевых функций.

## Содержание

- [Архитектура](#архитектура)
- [Структура репозитория](#структура-репозитория)
- [Инструменты MCP](#инструменты-mcp)
- [Быстрый старт](#быстрый-старт)
- [Режимы работы: на хосте и в контейнере](#режимы-работы-на-хосте-и-в-контейнере)
- [Тестовые абоненты](#тестовые-абоненты)
- [Токены доступа](#токены-доступа)
- [Трассировка (OpenTelemetry)](#трассировка-opentelemetry-в-open5gs-mcp)
- [Документация стенда](#документация-стенда)

## Архитектура

```
 Компьютер инженера                         Сервер лаборатории
┌────────────────────┐   HTTP + токен    ┌──────────────────────────────────────────────┐
│ Инженер + opencode │ ────────────────► │ open5gs-mcp (Go)                             │
│ (агент, MCP-клиент)│   WireGuard       │   tools · токены · OpenTelemetry ──► Jaeger  │
└─────────┬──────────┘                   │        │                                     │
          │ запросы к модели             │        ▼  docker ps / logs / exec mongosh    │
          ▼                              │ ┌──────────────────────────────────────────┐ │
   DeepSeek API (модель)                 │ │ Ядро 5G (docker compose «5g»)            │ │
                                         │ │ AMF SMF AUSF UDM UDR PCF NSSF BSF NRF SCP│ │
                                         │ │ eUPF + NAT · MongoDB · UERANSIM (gNB+UE) │ │
                                         │ └──────────────────────────────────────────┘ │
                                         └──────────────────────────────────────────────┘
```

| Компонент | Версия |
|---|---|
| Open5GS (control plane, по контейнеру на функцию) | 2.8.0 |
| eUPF (user plane, eBPF/XDP) | 0.7.2 |
| UERANSIM (симулятор базовой станции и телефона) | 3.3.0 |
| MongoDB (база абонентов, в памяти) | 8.0.34 |
| open5gs-mcp | Go, официальный [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) |

## Структура репозитория

```
niit-2571/
├── open5gs-mcp/      MCP-сервер на Go
│   ├── main.go         запуск, регистрация инструментов, HTTP + проверка токена
│   ├── status.go       open5gs_status
│   ├── logs.go         nf_logs — логи сигнальных NF
│   ├── subscribers.go  инструменты для абонентов (MongoDB)
│   ├── backup.go       core_backup / core_restore
│   ├── hostprobe.go    агент хоста (-host-probe) и open5gs_upf_ping
│   ├── tokens.go       выпуск и отзыв токенов
│   └── tracing.go      OpenTelemetry
├── lab/              стенд: docker-compose.yml, конфиги NF, тестовые абоненты, docs/
├── deploy/issue29/   запуск MCP в контейнере + агент хоста как служба systemd
├── docs/             документация по использованию утилит (токены, OpenTelemetry)
└── .github/workflows сборка и проверка образа MCP
```

## Инструменты MCP

| Инструмент | Что делает | Режим |
|---|---|---|
| `open5gs_status` | какие компоненты ядра работают, какие нет | везде |
| `nf_logs` | логи сигнальных NF одной лентой по времени; фильтры по IMSI (и его SUCI), уровню, периоду | везде |
| `find_subscriber` 🚧 | «вот ID и период — разберись»: IMSI, MSISDN или IP → IMSI → хронология | ветка `customer-finder` |
| `list_subscribers`, `get_subscriber` | список и карточка абонента | через агента хоста |
| `add_subscriber`, `set_subscriber_status`, `delete_subscriber` | изменение абонентов | через агента хоста |
| `open5gs_upf_ping` | проверка связности UPF → SMF | через агента хоста |
| `core_backup`, `core_restore` | бэкап и восстановление ядра и базы | только на хосте |


## Быстрый старт

**1. Стенд** (на сервере, в `lab/`):

```bash
cd ~/niit-2571/lab
docker compose up -d --build --wait
docker compose ps
```

**2. MCP-сервер** (на сервере):

```bash
cd ~/niit-2571/open5gs-mcp
go vet . && go test ./... && go build -o open5gs-mcp .
./open5gs-mcp token create <ваше-имя> 30d 
./open5gs-mcp -http 0.0.0.0:8766
```

**3. Клиент** (`opencode.json` на своём компьютере):

```json
{
  "mcp": {
    "open5gs": {
      "type": "remote",
      "url": "http://10.1.18.11:8766/mcp",
      "headers": { "Authorization": "Bearer {env:MCP_TOKEN}" }
    }
  },
  "permission": { "bash": "ask", "edit": "ask" }
}
```

```bash
export MCP_TOKEN=mcp_…
opencode          # запускать из папки, где лежит этот opencode.json
```

## Режимы работы: на хосте и в контейнере

Код один и тот же, режим выбирается переменной `PROBE_SOCKET`.

| | На хосте | В контейнере (целевой) |
|---|---|---|
| Запуск | `./open5gs-mcp -http …` | контейнер `mcp` + `open5gs-mcp -host-probe <сокет>` от root |
| `PROBE_SOCKET` | не задан (`unset PROBE_SOCKET`) | путь к сокету агента |
| Кто вызывает `docker` | сам сервер | агент хоста, только разрешённые операции |
| Для чего | разработка и тесты | постоянная работа |


## Тестовые абоненты

При каждом старте `mongodb` загружаются 20 абонентов: IMSI `999700000000101`–`120`,
MSISDN `99970000` + последние три цифры IMSI.

| IMSI | Особенность | Результат регистрации |
|---|---|---|
| 101 | обычный | регистрация + IP из пула 10.45.0.x |
| 110 | статический IP 10.45.1.110 | получает именно этот адрес |
| 115 | два MSISDN: 99970000115 и 99970000215 | регистрация |
| 119 | свои K/OPc | отказ: `MAC failure` |

Полный список — в [`lab/docs/04-development.md`](lab/docs/04-development.md).

## Документация стенда

| Документ | О чём |
|---|---|
| [`lab/README.md`](lab/README.md) | состав стенда, адреса, запуск |
| [`lab/docs/01-5g-basics.md`](lab/docs/01-5g-basics.md) | основы 5G: функции, интерфейсы, идентификаторы |
| [`lab/docs/02-build-and-startup.md`](lab/docs/02-build-and-startup.md) | как собран стенд и что делает каждый конфиг |
| [`lab/docs/03-call-flow.md`](lab/docs/03-call-flow.md) | путь от запуска gNB до ответа на ping, с логами |
| [`lab/docs/04-development.md`](lab/docs/04-development.md) | разработка: UE, тестовые абоненты, nr-cli |
