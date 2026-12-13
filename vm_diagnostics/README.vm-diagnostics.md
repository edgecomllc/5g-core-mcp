# Расширенная диагностика VM

`vm_diagnostics` собирает данные на Linux-хосте, где напрямую запущен Go MCP. У инструмента нет аргументов. В подключённом чате можно написать **«Проведи расширенную диагностику VM»**, **«Проверь, как чувствует себя сервер»** или **«Посмотри, что происходит с дисками и fail2ban»**.

Отчёт показывает загрузку CPU, vCPU, RAM и swap, занятое место на локальных файловых системах, ОС, ядро, версии ключевых пакетов, доступные обновления по имеющимся индексам APT и отметку о перезагрузке. В части systemd видны состояния служб, ошибки ядра и сводки для fail2ban, SSH, Docker, containerd и journald. Журналы анализируются за 24 часа с ограничением объёма. Чтение выполняется с правами процесса MCP. Недоступные проверки обозначаются в отчёте.

Для каждой доступной службы `journal` описывает до 200 последних записей всех уровней, а `warning_error_journal` отдельно читает до 200 последних предупреждений и ошибок. Выборки пересекаются. `signal_times` показывает первое и последнее наблюдение каждого распознанного типа события в выборке. Сообщения systemd о запуске, остановке и запланированном рестарте выделены отдельно. Журнал ядра охватывает текущую загрузку в пределах 24 часов. Если юнит fail2ban отсутствует, отчёт показывает `not-found` и отдельно проверяет файловый журнал.

В `warning_error_journal`, журнале ядра и файловом журнале fail2ban поле `message_groups` содержит до шести коротких фрагментов с приоритетом, количеством одинаковых сообщений после очистки и временем первого и последнего появления. При очистке маскируются типовые секреты, IP-адреса, URL и имена при ошибках входа. `message_groups_omitted` показывает число групп, оставшихся за пределами отчёта. Причину инцидента следует сверять с исходным журналом на VM.

## Fail2Ban на тестовой Ubuntu VM

Юнит `fail2ban.service` ставится из пакета `fail2ban`. Для проверки журнала на отдельном стенде оставьте jail выключенными. До первой установки создайте каталог `/etc/fail2ban/jail.d` и добавьте файл `/etc/fail2ban/jail.d/99-mcp-test.local`.

```ini
[DEFAULT]
enabled = false

[sshd]
enabled = false
```

В `/etc/fail2ban/fail2ban.local` задайте путь, который читает MCP.

```ini
[Definition]
logtarget = /var/log/fail2ban.log
loglevel = INFO
```

На стенде без Fail2Ban временно запретите автозапуск юнита на время установки. Проверьте конфигурацию и убедитесь, что в выводе `fail2ban-client -d` нет добавляемых jail.

```bash
sudo systemctl mask --runtime fail2ban.service
sudo apt update
sudo apt install --no-install-recommends fail2ban
sudo fail2ban-client -t
sudo fail2ban-client -d
```

Создайте системную группу и настройте права на файл. Если группа уже существует, пропустите `groupadd`.

```bash
sudo groupadd --system mcp-fail2ban
sudo touch /var/log/fail2ban.log
sudo chown root:mcp-fail2ban /var/log/fail2ban.log
sudo chmod 0640 /var/log/fail2ban.log
```

В существующем правиле `/etc/logrotate.d/fail2ban` для этого журнала укажите `su root mcp-fail2ban` и `create 0640 root mcp-fail2ban`. Сохраните остальные параметры, включая команду переоткрытия журнала после ротации. После проверки снимите временную маску и запустите службу.

```bash
sudo logrotate -d /etc/logrotate.d/fail2ban
sudo systemctl unmask --runtime fail2ban.service
sudo systemctl enable --now fail2ban.service
sudo fail2ban-client status
sudo fail2ban-client get logtarget
sudo stat -c '%A %U:%G %n' /var/log/fail2ban.log
```

Ожидаемый результат на проверочном стенде — `Number of jail: 0`. Добавьте `mcp-fail2ban` к группам процесса MCP вместе с `systemd-journal`. Для systemd-службы MCP это можно сделать через `SupplementaryGroups=systemd-journal mcp-fail2ban`. Для тестового запуска с `setpriv` укажите числовые ID обеих групп в `--groups`. После запуска MCP проверьте, что `systemd.fail2ban_file` содержит записи и поле `problem` отсутствует.

## Сборка

Запускайте команды из корня репозитория. Требуемая версия Go указана в `open5gs-mcp/go.mod`. Команда временно подключает исходники и регистрацию инструмента через `go build -overlay`. Расширенный бинарник в прямом режиме добавляет `vm_diagnostics` к существующим инструментам. Стандартная сборка из `open5gs-mcp` продолжает собирать исходный набор инструментов.

```bash
go run ./vm_diagnostics/cmd/build-vm-diagnostics/main.go -test
go run ./vm_diagnostics/cmd/build-vm-diagnostics/main.go -o open5gs-mcp-vm
```

Сборка Linux amd64 на рабочем компьютере выглядит так.

```powershell
go run ./vm_diagnostics/cmd/build-vm-diagnostics/main.go -goos linux -goarch amd64 -o open5gs-mcp-vm-linux-amd64
```

## Отдельная проверка на server1

Поместите расширенный бинарник в рабочую папку своей учётной записи на сервере. Проверьте архитектуру командой `uname -m`, а свободный порт командой `ss -ltn`. Ниже порт `18081` приведён как пример. В режиме проверки новый процесс слушает только loopback и публикует только `vm_diagnostics`. Используйте отдельный тестовый токен, подготовленный для этого запуска.

```bash
chmod 700 ./open5gs-mcp-vm-linux-amd64
read -rsp 'Токен тестового MCP: ' MCP_TOKEN
printf '\n'
export MCP_TOKEN
env -u PROBE_SOCKET MCP_VM_DIAGNOSTICS_ONLY=1 \
  ./open5gs-mcp-vm-linux-amd64 -http 127.0.0.1:18081 -version v1
```

Для обычного расширенного запуска уберите `MCP_VM_DIAGNOSTICS_ONLY=1` и используйте параметры вашего экземпляра MCP. На этапе проверки держите тестовый процесс в отдельном терминале и завершите его через `Ctrl+C`.

## Новый чат Codex

Откройте SSH-туннель поверх WireGuard в отдельном окне. Подставьте фактический адрес `server1` и порт тестового экземпляра.

```powershell
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:18081:127.0.0.1:18081 devel@10.1.18.11
```

Добавьте в настройки локального Codex отдельное подключение. `bearer_token_env_var` содержит имя переменной окружения.

```toml
[mcp_servers.niit2571_vm]
url = "http://127.0.0.1:18081/v1/mcp"
bearer_token_env_var = "NIIT2571_VM_TOKEN"
enabled_tools = ["vm_diagnostics"]
```

Перед запуском нового локального чата передайте тот же токен процессу Codex. Для Codex CLI в PowerShell это можно сделать так.

```powershell
$env:NIIT2571_VM_TOKEN = Read-Host 'Токен тестового MCP' -MaskInput
codex
```

В новом чате команда `/mcp` покажет доступные серверы. Затем отправьте запрос о проверке VM и сверьте хост, время замера и разделы отчёта. [Настройка MCP в Codex](https://learn.chatgpt.com/docs/extend/mcp)
