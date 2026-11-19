#!/bin/sh
# Healthy once the NRF lists a function of this type as registered. The NRF itself only has to answer.
nrf=http://10.2.0.10:7777/nnrf-nfm/v1/nf-instances
if [ "$NF" = nrf ]; then
  exec curl -fs -o /dev/null --http2-prior-knowledge "$nrf"
fi
curl -s --http2-prior-knowledge "$nrf?nf-type=$(echo "$NF" | tr a-z A-Z)" | grep -q '"totalItemCount":[1-9]'
