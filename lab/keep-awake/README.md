# keep-awake: workaround for VMs that wake up late

A temporary workaround for hosts whose timers fire late, as on the VirtualBox VM `lab1`. When the VM is mostly idle, a program that sleeps for 10 ms sometimes wakes up only 0.2 to 0.8 s later. Two parts of the lab do not tolerate that:

- UERANSIM's simulated radio link between `nr-ue` and `nr-gnb` counts as lost when its heartbeats, sent every 1 to 1.2 s, stop for 2 s. After that the UE cannot get its connection back. Ping through `uesimtun0` works for a while and then stops for good. The UE log shows `Radio link failure detected`, and the gNB log shows `Discarding RRC Setup Request, UE context already exists`. Restarting the containers does not help, because the next late wake-up breaks it again.
- The NRF drops a network function whose heartbeat, sent every 10 s, is more than 1 s late. `nrf.log` then shows `No heartbeat` again and again, and the network functions register again.

`keep-awake` runs one thread per CPU that wakes up every 10 ms, so the VM is never fully idle. On `lab1` this took the late wake-ups from 13 or 14 in 30 s to none, and a 5-minute ping through the tunnel lost no packets. It runs on the host itself (the VM), not in a container, and uses about 0.5% of each CPU.

The real fix is on the machine that runs the VM, see [Fixing the host](#fixing-the-host). Remove the workaround once that is done.

| File | Contents |
|---|---|
| `keep-awake.py` | The program, installed as `/usr/local/bin/keep-awake` |
| `keep-awake.service` | systemd unit that runs it at boot, as an unprivileged user |
| `check-stalls.py` | Counts late wake-ups for 30 s, to see whether a host needs the workaround |

## Check whether a host needs it

Run this on the host, while the lab is idle:

```bash
python3 check-stalls.py
```

A healthy host reports `0 wake-ups more than 50 ms late in 30 s`. `lab1` reported 13 or 14, up to 0.6 s late. For a longer run, pass the number of seconds, for example `python3 check-stalls.py 300`.

## Install

From the project directory on your computer, copy this directory to the remote:

```bash
scp -r keep-awake lab1:5g/
```

Then on the remote:

```bash
cd ~/5g/keep-awake
sudo install -m 755 keep-awake.py /usr/local/bin/keep-awake
sudo install -m 644 keep-awake.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now keep-awake
```

`enable --now` starts the service now and at every boot.

## Check that it works

```bash
systemctl status keep-awake
python3 check-stalls.py
```

`status` should show `active (running)`, and its `CPU:` line shows how much CPU time the service has used so far. The check should now report 0 late wake-ups.

A UE that already lost its radio link stays broken. Stop the gNB and the UE (not the containers):

```bash
cd ~/5g
docker compose exec ueransim sh -c 'kill $(pidof nr-ue nr-gnb)'
```

Then start `nr-gnb` and `nr-ue` again as in the [quick start](../README.md#quick-start), and leave a ping through the tunnel running for a few minutes:

```bash
docker compose exec ueransim ping -I uesimtun0 8.8.8.8
```

## Remove

Once the host is fixed, stop the service and check again:

```bash
sudo systemctl stop keep-awake
python3 ~/5g/keep-awake/check-stalls.py
```

If the check reports 0 late wake-ups without the service, remove it:

```bash
sudo systemctl disable keep-awake
sudo rm /etc/systemd/system/keep-awake.service /usr/local/bin/keep-awake
sudo systemctl daemon-reload
```

Otherwise start it again with `sudo systemctl start keep-awake`.

## Fixing the host

The delays come from the machine that runs the VM. Inside the VM, nothing is busy while they happen. Worth checking on that machine:

- On a Windows host, Hyper-V, WSL2, Windows Sandbox and Memory Integrity (Core Isolation) all make VirtualBox run on top of Hyper-V, which is much slower. VirtualBox then shows a green turtle icon in the VM window's status bar.
- The power plan, and whether the host throttles the VM while its window is minimized.
- Other load on the host.
- Running the lab in a KVM VM or on bare metal instead.
