# NRU HSE · niit-2571 · MCP server for a compact 5G core

**English** · [Русский](#niit-2571--mcp-сервер-для-компактного-5g-ядра)

> This repo is a student's project (MIEM HSE): an MCP server through which an AI agent operates a compact
> 5G core and investigates subscriber problems. The lab runs Open5GS, but the server works
> with the core only through Docker, the subscriber database and NF logs, so the approach
> is not tied to Open5GS.

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](open5gs-mcp/go.mod)
[![MCP Go SDK](https://img.shields.io/badge/MCP_Go_SDK-1.8.0-6E56CF)](https://github.com/modelcontextprotocol/go-sdk)
[![OpenTelemetry](https://img.shields.io/badge/OpenTelemetry-traces-F5A800?logo=opentelemetry&logoColor=white)](docs/openTelemetry.md)
[![License](https://img.shields.io/badge/license-Apache_2.0-blue)](LICENSE)
[![Open5GS](https://img.shields.io/badge/Open5GS-2.8.0-2E7D32)](https://open5gs.org)
[![eUPF](https://img.shields.io/badge/eUPF-0.7.2-2E7D32)](https://github.com/edgecomllc/eupf)
[![UERANSIM](https://img.shields.io/badge/UERANSIM-3.3.0-2E7D32)](https://github.com/aligungr/UERANSIM)
[![Go MCP image](https://github.com/edgecomllc/niit-2571/actions/workflows/go-mcp.yml/badge.svg)](https://github.com/edgecomllc/niit-2571/actions/workflows/go-mcp.yml)

A lab 5G core (Open5GS) and the MCP server `open5gs-mcp`, through which an AI agent
(opencode, Cursor, etc.) checks the state of the core, manages subscribers and works out
what happened to a particular subscriber from the network functions' logs.

## Contents

- [Architecture](#architecture)
- [Repository layout](#repository-layout)
- [MCP tools](#mcp-tools)
- [Quick start](#quick-start)
- [Run modes: on the host and in a container](#run-modes-on-the-host-and-in-a-container)
- [Test subscribers](#test-subscribers)
- [Roadmap](#roadmap)
- [Access tokens](docs/tokens.md)
- [Tracing (OpenTelemetry)](docs/openTelemetry.md)
- [Documentation](#documentation)

## Architecture

```
 Engineer's computer                        Lab server
┌────────────────────┐   HTTP + token    ┌──────────────────────────────────────────────┐
│ Engineer + opencode│ ────────────────► │ open5gs-mcp (Go)                             │
│ (agent, MCP client)│   WireGuard       │   tools · tokens · OpenTelemetry ──► Jaeger  │
└─────────┬──────────┘                   │        │                                     │
          │ model requests               │        ▼  docker ps / logs / exec mongosh    │
          ▼                              │ ┌──────────────────────────────────────────┐ │
   DeepSeek API (model)                  │ │ 5G core (docker compose "5g")            │ │
                                         │ │ AMF SMF AUSF UDM UDR PCF NSSF BSF NRF SCP│ │
                                         │ │ eUPF + NAT · MongoDB · UERANSIM (gNB+UE) │ │
                                         │ └──────────────────────────────────────────┘ │
                                         └──────────────────────────────────────────────┘
```

| Component | Version |
|---|---|
| Open5GS (control plane, one container per function) | 2.8.0 |
| eUPF (user plane, eBPF/XDP) | 0.7.2 |
| UERANSIM (base station and phone simulator) | 3.3.0 |
| MongoDB (subscriber database, in memory) | 8.0.34 |
| open5gs-mcp | Go, official [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) |

## Repository layout

```
niit-2571/
├── open5gs-mcp/      MCP server in Go
│   ├── main.go         start-up, tool registration, HTTP + token check
│   ├── status.go       open5gs_status
│   ├── logs.go         nf_logs — logs of the signalling NFs
│   ├── finder.go       find_subscriber — subscriber by IMSI, MSISDN or IP
│   ├── subscribers.go  subscriber tools (MongoDB)
│   ├── backup.go       core_backup / core_restore / core_last_backup / core_last_restore
│   ├── hostprobe.go    host agent (-host-probe) and open5gs_upf_ping
│   ├── tokens.go       issuing and revoking tokens
│   └── tracing.go      OpenTelemetry
├── lab/              the lab: docker-compose.yml, NF configs, test subscribers, docs/
├── deploy/issue29/   MCP in a container + host agent as a systemd service
├── docs/             guides for the utilities (tokens, OpenTelemetry)
└── .github/workflows build and verification of the MCP image
```

## MCP tools

| Tool | What it does | Mode |
|---|---|---|
| `open5gs_status` | which core components are up and which are down | everywhere |
| `nf_logs` | logs of the signalling NFs merged in time order; filters by IMSI (and its SUCI), level, period | everywhere |
| `find_subscriber` | "here is an ID and a period, find out": IMSI, MSISDN or IP → IMSI → timeline | everywhere |
| `list_subscribers`, `get_subscriber` | subscriber list and a subscriber's record | through the host agent |
| `add_subscriber`, `set_subscriber_status`, `delete_subscriber` | changing subscribers | through the host agent |
| `open5gs_upf_ping` | connectivity check UPF → SMF | through the host agent |
| `core_backup`, `core_restore` | back up and restore the core and the database | on the host only |
| `core_last_backup`, `core_last_restore` | when the last backup or restore finished and how it went | on the host only |

## Quick start

**1. The lab** (on the server, in `lab/`):

```bash
cd ~/niit-2571/lab
docker compose up -d --build --wait
docker compose ps
```

**2. The MCP server** (on the server):

```bash
cd ~/niit-2571/open5gs-mcp
go vet . && go test ./... && go build -o open5gs-mcp .
./open5gs-mcp token create <your-name> 30d
./open5gs-mcp -http 0.0.0.0:8765      # endpoint: http://<server>:8765/v1/mcp
```

The API version in the path is set with `-version` or `MCP_VERSION`, `v1` by default.

**3. The client** (`opencode.json` on your computer):

```json
{
  "mcp": {
    "open5gs": {
      "type": "remote",
      "url": "http://<server>:8765/v1/mcp",
      "headers": { "Authorization": "Bearer {env:MCP_TOKEN}" }
    }
  },
  "permission": { "bash": "ask", "edit": "ask" }
}
```

```bash
export MCP_TOKEN=mcp_…
opencode          # start it in the folder that holds this opencode.json
```

## Run modes: on the host and in a container

The code is the same; the mode is selected by the `PROBE_SOCKET` variable.

| | On the host | In a container (target) |
|---|---|---|
| Start | `./open5gs-mcp -http …` | container `mcp` + `open5gs-mcp -host-probe <socket>` as root |
| `PROBE_SOCKET` | not set (`unset PROBE_SOCKET`) | path to the agent's socket |
| Who calls `docker` | the server itself | the host agent, allowed operations only |
| Used for | development and tests | day-to-day operation |

## Test subscribers

Each start of `mongodb` loads 20 subscribers: IMSI `999700000000101`–`120`,
MSISDN `99970000` + the last three digits of the IMSI.

| IMSI | Profile | Registration result |
|---|---|---|
| 101 | default | registers + IP from the 10.45.0.x pool |
| 110 | static IP 10.45.1.110 | gets exactly this address |
| 115 | two MSISDNs: 99970000115 and 99970000215 | registers |
| 119 | its own K/OPc | rejected: `MAC failure` |

The full list is in [`lab/docs/04-development.md`](lab/docs/04-development.md).

## Roadmap

**Done**

- Architecture: MCP server next to the core, HTTP transport, Go and the official MCP Go SDK (compared with FastMCP)
- Lab: the core on lab VMs, access to the model API, versioned MCP endpoint (`/v1/mcp`)
- Tools: subscriber CRUD, container status, backup and restore, per-subscriber diagnostics from log chains (`nf_logs`, `find_subscriber`)
- Operations: OpenTelemetry tracing, MCP Inspector
- Security: issuing and revoking access tokens
- QA: lab reset script, event generation through UERANSIM

**In progress**

- Extended diagnostics of the VM and server
- Extended health checks of the private network: NF, transport network, RAN
- `find_subscriber` by base station ID and by TEID; session details in eUPF logs

**Next**

- Tools: statistics (active subscribers, PDU sessions), incident replay, dumps and their analysis by the model, active checks (ping to subscribers), standard tool responses, telecom skills
- Operations: audit of recent actions, "history investigator" (who changed a setting and why)
- Security: access levels per account, ACLs, read-only and read-write users, corporate TLS certificates, minimal Linux rights for the MCP server
- Lab: rollout and update procedures for the MCP server
- QA: a set of test events and scenarios

## Documentation

| Document | About |
|---|---|
| [`docs/tokens.md`](docs/tokens.md) | access tokens: issuing, revoking, rotation |
| [`docs/openTelemetry.md`](docs/openTelemetry.md) | tracing: what works automatically and how to add steps |
| [`lab/README.md`](lab/README.md) | what the lab consists of, addresses, start-up |
| [`lab/docs/01-5g-basics.md`](lab/docs/01-5g-basics.md) | 5G basics: functions, interfaces, identifiers |
| [`lab/docs/02-build-and-startup.md`](lab/docs/02-build-and-startup.md) | how the lab is built and what each config does |
| [`lab/docs/03-call-flow.md`](lab/docs/03-call-flow.md) | from starting the gNB to a ping reply, with logs |
| [`lab/docs/04-development.md`](lab/docs/04-development.md) | development: UE, test subscribers, nr-cli |

---

## niit-2571 · MCP-сервер для компактного 5G-ядра

[English](#niit-2571--mcp-server-for-a-compact-5g-core) · **Русский**

> Студенческий проект (МИЭМ НИУ ВШЭ): MCP-сервер, через который ИИ-агент управляет
> компактным 5G-ядром и разбирает проблемы абонентов. На стенде работает Open5GS, но сервер
> общается с ядром только через Docker, базу абонентов и логи NF, поэтому подход не привязан
> к Open5GS.

Лабораторное 5G-ядро (Open5GS) и MCP-сервер `open5gs-mcp`, через который ИИ-агент
(opencode, Cursor и др.) проверяет состояние ядра, управляет абонентами и разбирает,
что происходило с конкретным абонентом — по логам сетевых функций.

### Содержание

- [Архитектура](#архитектура)
- [Структура репозитория](#структура-репозитория)
- [Инструменты MCP](#инструменты-mcp)
- [Быстрый старт](#быстрый-старт)
- [Режимы работы: на хосте и в контейнере](#режимы-работы-на-хосте-и-в-контейнере)
- [Тестовые абоненты](#тестовые-абоненты)
- [Дорожная карта](#дорожная-карта)
- [Токены доступа](docs/tokens.md)
- [Трассировка (OpenTelemetry)](docs/openTelemetry.md)
- [Документация](#документация)

### Архитектура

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

### Структура репозитория

```
niit-2571/
├── open5gs-mcp/      MCP-сервер на Go
│   ├── main.go         запуск, регистрация инструментов, HTTP + проверка токена
│   ├── status.go       open5gs_status
│   ├── logs.go         nf_logs — логи сигнальных NF
│   ├── finder.go       find_subscriber — абонент по IMSI, MSISDN или IP
│   ├── subscribers.go  инструменты для абонентов (MongoDB)
│   ├── backup.go       core_backup / core_restore / core_last_backup / core_last_restore
│   ├── hostprobe.go    агент хоста (-host-probe) и open5gs_upf_ping
│   ├── tokens.go       выпуск и отзыв токенов
│   └── tracing.go      OpenTelemetry
├── lab/              стенд: docker-compose.yml, конфиги NF, тестовые абоненты, docs/
├── deploy/issue29/   запуск MCP в контейнере + агент хоста как служба systemd
├── docs/             документация по использованию утилит (токены, OpenTelemetry)
└── .github/workflows сборка и проверка образа MCP
```

### Инструменты MCP

| Инструмент | Что делает | Режим |
|---|---|---|
| `open5gs_status` | какие компоненты ядра работают, какие нет | везде |
| `nf_logs` | логи сигнальных NF одной лентой по времени; фильтры по IMSI (и его SUCI), уровню, периоду | везде |
| `find_subscriber` | «вот ID и период — разберись»: IMSI, MSISDN или IP → IMSI → хронология | везде |
| `list_subscribers`, `get_subscriber` | список и карточка абонента | через агента хоста |
| `add_subscriber`, `set_subscriber_status`, `delete_subscriber` | изменение абонентов | через агента хоста |
| `open5gs_upf_ping` | проверка связности UPF → SMF | через агента хоста |
| `core_backup`, `core_restore` | бэкап и восстановление ядра и базы | только на хосте |
| `core_last_backup`, `core_last_restore` | когда закончились последний бэкап и восстановление и чем | только на хосте |

### Быстрый старт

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
./open5gs-mcp -http 0.0.0.0:8765      # адрес: http://<server>:8765/v1/mcp
```

Версия API в пути задаётся флагом `-version` или переменной `MCP_VERSION`, по умолчанию `v1`.

**3. Клиент** (`opencode.json` на своём компьютере):

```json
{
  "mcp": {
    "open5gs": {
      "type": "remote",
      "url": "http://<server>:8765/v1/mcp",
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

### Режимы работы: на хосте и в контейнере

Код один и тот же, режим выбирается переменной `PROBE_SOCKET`.

| | На хосте | В контейнере (целевой) |
|---|---|---|
| Запуск | `./open5gs-mcp -http …` | контейнер `mcp` + `open5gs-mcp -host-probe <сокет>` от root |
| `PROBE_SOCKET` | не задан (`unset PROBE_SOCKET`) | путь к сокету агента |
| Кто вызывает `docker` | сам сервер | агент хоста, только разрешённые операции |
| Для чего | разработка и тесты | постоянная работа |

### Тестовые абоненты

При каждом старте `mongodb` загружаются 20 абонентов: IMSI `999700000000101`–`120`,
MSISDN `99970000` + последние три цифры IMSI.

| IMSI | Особенность | Результат регистрации |
|---|---|---|
| 101 | обычный | регистрация + IP из пула 10.45.0.x |
| 110 | статический IP 10.45.1.110 | получает именно этот адрес |
| 115 | два MSISDN: 99970000115 и 99970000215 | регистрация |
| 119 | свои K/OPc | отказ: `MAC failure` |

Полный список — в [`lab/docs/04-development.md`](lab/docs/04-development.md).

### Дорожная карта

**Сделано**

- Архитектура: MCP-сервер рядом с ядром, транспорт HTTP, Go и официальный MCP Go SDK (сравнили с FastMCP)
- Стенд: ядро на виртуальных машинах лаборатории, доступ к API модели, версионирование MCP (`/v1/mcp`)
- Инструменты: CRUD абонентов, статус контейнеров, бэкап и восстановление, диагностика абонента по цепочкам логов (`nf_logs`, `find_subscriber`)
- Эксплуатация: трассировка OpenTelemetry, MCP Inspector
- Безопасность: выпуск и отзыв токенов доступа
- Тестирование: скрипт восстановления стенда, генерация событий через UERANSIM

**В работе**

- Расширенная диагностика VM и сервера
- Расширенная проверка работоспособности сети: NF, транспортная сеть, RAN
- `find_subscriber` по ID базовой станции и по TEID; данные сессий в логах eUPF

**Дальше**

- Инструменты: статистика (активные абоненты, PDU-сессии), воспроизведение истории инцидента, дампы и их анализ моделью, активные проверки (ping до абонентов), стандартизация ответов, telecom skills
- Эксплуатация: аудит последних действий, «исследователь истории» (кто и зачем менял настройку)
- Безопасность: уровни доступа по учётным записям, ACL, пользователи на чтение и на чтение-запись, корпоративные TLS-сертификаты, ограничение прав MCP-сервера в Linux
- Стенд: процедуры выкатки и обновления MCP-сервера
- Тестирование: набор тестовых событий и сценариев

### Документация

| Документ | О чём |
|---|---|
| [`docs/tokens.md`](docs/tokens.md) | токены доступа: выпуск, отзыв, ротация |
| [`docs/openTelemetry.md`](docs/openTelemetry.md) | трассировка: что работает само и как добавить шаги |
| [`lab/README.md`](lab/README.md) | состав стенда, адреса, запуск |
| [`lab/docs/01-5g-basics.md`](lab/docs/01-5g-basics.md) | основы 5G: функции, интерфейсы, идентификаторы |
| [`lab/docs/02-build-and-startup.md`](lab/docs/02-build-and-startup.md) | как собран стенд и что делает каждый конфиг |
| [`lab/docs/03-call-flow.md`](lab/docs/03-call-flow.md) | путь от запуска gNB до ответа на ping, с логами |
| [`lab/docs/04-development.md`](lab/docs/04-development.md) | разработка: UE, тестовые абоненты, nr-cli |
