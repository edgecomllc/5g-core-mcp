FROM ghcr.io/edgecomllc/eupf:0.7.2@sha256:01ad44889ce546ae0720cdc9e648889e9a653d40a20a1867d6751ae6cbb6cb08

# Turns off the REST API framework's debug banner and per-route log lines.
ENV GIN_MODE=release

COPY config.yml /etc/eupf/config.yml
COPY start.sh /start.sh
ENTRYPOINT ["/bin/sh", "/start.sh"]
