#!/bin/bash
set -euo pipefail

# N2: the gNB only knows 10.1.0.1:38412. Hand the SCTP association to the AMF.
iptables -t nat -A PREROUTING -d 10.1.0.1 -p sctp --dport 38412 -j DNAT --to-destination 10.2.0.5
# The AMF's default gateway is Docker's bridge, so its replies only come back here if they are
# addressed to this container.
iptables -t nat -A POSTROUTING -d 10.2.0.5 -p sctp -j MASQUERADE

# N6: replies to UE addresses go back to eUPF, which tunnels them to the gNB.
ip route replace 10.45.0.0/16 via 10.2.0.3
iptables -t nat -A POSTROUTING -s 10.45.0.0/16 -j MASQUERADE

echo "NAT rules installed"
exec sleep infinity
