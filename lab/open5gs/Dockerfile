ARG OPEN5GS_VERSION=2.8.0
ARG OPEN5GS_DEB_VERSION=2.8.0~noble5
ARG OPEN5GS_SRC_SHA256=a04d66f66f6df62a376a2434a05a7268e08e4fc0cc1b9c56221467689a8b56ab
ARG OPEN5GS_PPA_KEY=CA542085D893C03492F35E1EACC46E8E238249B1
ARG MONGODB_VERSION=8.0.34
ARG MONGOSH_VERSION=2.14.0
ARG MONGODB_KEY=4B0752C1BCA238C0B4EE14DC41DE058A4E7DCA05
ARG NODE_VERSION=20.20.2
ARG NODE_SHA256=df770b2a6f130ed8627c9782c988fda9669fa23898329a61a871e32f965e007d
ARG DEBIAN_FRONTEND=noninteractive

FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852 AS base
ARG OPEN5GS_PPA_KEY
ARG MONGODB_KEY
ARG DEBIAN_FRONTEND
# Repository keys are checked against pinned fingerprints, so a rotated key fails the build.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg xz-utils iproute2 procps \
    && curl -fsSL "https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x${OPEN5GS_PPA_KEY}" \
        | gpg --dearmor -o /usr/share/keyrings/open5gs.gpg \
    && curl -fsSL https://pgp.mongodb.com/server-8.0.asc \
        | gpg --dearmor -o /usr/share/keyrings/mongodb-server-8.0.gpg \
    && gpg --show-keys --with-colons /usr/share/keyrings/open5gs.gpg \
        | awk -F: '$1 == "fpr" { print $10 }' | grep -qx "${OPEN5GS_PPA_KEY}" \
    && gpg --show-keys --with-colons /usr/share/keyrings/mongodb-server-8.0.gpg \
        | awk -F: '$1 == "fpr" { print $10 }' | grep -qx "${MONGODB_KEY}" \
    && echo "deb [signed-by=/usr/share/keyrings/open5gs.gpg] https://ppa.launchpadcontent.net/open5gs/latest/ubuntu noble main" \
        > /etc/apt/sources.list.d/open5gs.list \
    && echo "deb [signed-by=/usr/share/keyrings/mongodb-server-8.0.gpg] https://repo.mongodb.org/apt/ubuntu noble/mongodb-org/8.0 multiverse" \
        > /etc/apt/sources.list.d/mongodb-org-8.0.list \
    && rm -rf /var/lib/apt/lists/*

FROM base AS source
ARG OPEN5GS_VERSION
ARG OPEN5GS_SRC_SHA256
RUN curl -fsSL -o /tmp/open5gs.tar.gz "https://github.com/open5gs/open5gs/archive/refs/tags/v${OPEN5GS_VERSION}.tar.gz" \
    && echo "${OPEN5GS_SRC_SHA256}  /tmp/open5gs.tar.gz" | sha256sum -c - \
    && mkdir /src \
    && tar -xzf /tmp/open5gs.tar.gz -C /src --strip-components=1 \
    && rm /tmp/open5gs.tar.gz

# One network function per image: NF is its name, for example amf.
FROM base AS nf
ARG OPEN5GS_DEB_VERSION
ARG DEBIAN_FRONTEND
RUN apt-get update \
    && apt-get install -y --no-install-recommends "open5gs=${OPEN5GS_DEB_VERSION}" \
    && rm -rf /var/lib/apt/lists/*
COPY --chmod=755 healthcheck.sh /healthcheck.sh
ARG NF
ENV NF=${NF}
COPY config/${NF}.yaml /etc/open5gs/${NF}.yaml
CMD exec "open5gs-${NF}d" -c "/etc/open5gs/${NF}.yaml"

FROM base AS mongodb
ARG MONGODB_VERSION
ARG MONGOSH_VERSION
ARG DEBIAN_FRONTEND
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        "mongodb-org-server=${MONGODB_VERSION}" \
        "mongodb-mongosh=${MONGOSH_VERSION}" \
    && rm -rf /var/lib/apt/lists/*
COPY --from=source --chmod=644 /src/docs/assets/webui/mongo-init.js /usr/local/share/open5gs/mongo-init.js
COPY --from=source --chmod=755 /src/misc/db/open5gs-dbctl /usr/local/bin/open5gs-dbctl
COPY --chmod=644 test-subscribers.js /usr/local/share/open5gs/test-subscribers.js
COPY --chmod=755 mongodb.sh /mongodb.sh
CMD ["/bin/bash", "/mongodb.sh"]

FROM base AS webui
ARG NODE_VERSION
ARG NODE_SHA256
RUN curl -fsSL -o /tmp/node.tar.xz "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz" \
    && echo "${NODE_SHA256}  /tmp/node.tar.xz" | sha256sum -c - \
    && tar -xJf /tmp/node.tar.xz -C /usr/local --strip-components=1 --no-same-owner \
    && rm /tmp/node.tar.xz
ENV NEXT_TELEMETRY_DISABLED=1
# The same steps as the official WebUI installer. The build skips files below a node_modules
# directory, so it runs elsewhere and the result moves afterwards.
COPY --from=source /src/webui /tmp/webui
RUN cd /tmp/webui \
    && npm clean-install \
    && npm run build \
    && mkdir -p /usr/lib/node_modules \
    && mv /tmp/webui /usr/lib/node_modules/open5gs \
    && rm -rf /root/.npm
WORKDIR /usr/lib/node_modules/open5gs
ENV NODE_ENV=production HOSTNAME=0.0.0.0 PORT=9999
CMD ["node", "server/index.js"]
