#!/usr/bin/env python3
# Sleeps 10 ms at a time and counts the wake-ups that come more than 50 ms late.
# Usage: check-stalls.py [seconds], default 30.
import sys
import time

duration = float(sys.argv[1]) if len(sys.argv) > 1 else 30
delays = []
last = time.monotonic()
end = last + duration
while last < end:
    time.sleep(0.01)
    now = time.monotonic()
    if now - last > 0.06:
        delays.append(now - last - 0.01)
    last = now

result = f"{len(delays)} wake-ups more than 50 ms late in {duration:g} s"
if delays:
    result += f", the worst {max(delays):.2f} s late"
print(result)
