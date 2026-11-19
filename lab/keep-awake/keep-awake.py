#!/usr/bin/env python3
# Some VMs wake up late when all their CPUs are idle: a 10 ms sleep can take most of a second.
# A timer that fires every 10 ms on every CPU keeps such a VM from going fully idle.
import os
import threading
import time


def wake_every_10ms(cpu):
    os.sched_setaffinity(threading.get_native_id(), {cpu})
    while True:
        time.sleep(0.01)


for cpu in sorted(os.sched_getaffinity(0)):
    threading.Thread(target=wake_every_10ms, args=(cpu,)).start()
