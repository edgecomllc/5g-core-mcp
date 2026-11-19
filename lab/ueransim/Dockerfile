FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852 AS build

ARG UERANSIM_VERSION=v3.3.0
ARG UERANSIM_COMMIT=6bf5a1a96aaef6ae8778b9d8b477ac6e2bbf8156
ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
    && apt-get install -y --no-install-recommends build-essential cmake git ca-certificates libsctp-dev \
    && rm -rf /var/lib/apt/lists/*
# A tag can be moved; the commit check makes sure it still points at the tested source.
RUN git clone --depth 1 --branch "${UERANSIM_VERSION}" https://github.com/aligungr/UERANSIM.git /src \
    && test "$(git -C /src rev-parse HEAD)" = "${UERANSIM_COMMIT}" \
    && CMAKE_BUILD_PARALLEL_LEVEL="$(nproc)" make -C /src

FROM ubuntu:24.04@sha256:fe81560990fae86dc4743202b2cb4d3df98d0bcf949173cecef15ce1127ef852

ARG DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
    && apt-get install -y --no-install-recommends libsctp1 iproute2 iputils-ping \
    && rm -rf /var/lib/apt/lists/*

COPY --from=build /src/build/ /opt/ueransim/build/
COPY gnb.yaml ue.yaml /opt/ueransim/config/
ENV PATH=/opt/ueransim/build:$PATH
WORKDIR /opt/ueransim
CMD ["sleep", "infinity"]
