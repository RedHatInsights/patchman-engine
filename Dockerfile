ARG BUILDIMG=registry.access.redhat.com/ubi10
ARG RUNIMG=registry.access.redhat.com/ubi10-micro
FROM ${BUILDIMG} AS devimg

# install build, development and test environment
# UBI10 has no postgresql dnf module. Prefer RHEL repos; fall back to @insights COPR
# when postgresql18 is unavailable (e.g. developer host without subscription).
# The COPR pg_repack el10 RPM is incorrectly linked against PG16, so build from source.
# Match current RDS pg_repack extension version (1.5.3).
ARG PG_REPACK_VERSION=1.5.3
RUN (dnf list --quiet postgresql18.$HOSTTYPE || curl -o /etc/yum.repos.d/postgresql.repo \
    https://copr.fedorainfracloud.org/coprs/g/insights/postgresql-18/repo/rhel-10/group_insights-postgresql-18-rhel-10.repo) && \
    dnf install -y go-toolset postgresql18 postgresql18-server postgresql18-server-devel \
        postgresql18-static diffutils rpm-devel gcc make openssl-devel readline-devel \
        zlib-devel redhat-rpm-config libzstd-devel lz4-devel && \
    dnf clean all

# Build pg_repack from source against the installed PostgreSQL (COPR RPM links PG16).
RUN curl -fsSL -o /tmp/pg_repack.tgz \
        https://github.com/reorg/pg_repack/archive/refs/tags/ver_${PG_REPACK_VERSION}.tar.gz && \
    tar -xzf /tmp/pg_repack.tgz -C /tmp && \
    make -C /tmp/pg_repack-ver_${PG_REPACK_VERSION} USE_PGXS=1 all install && \
    rm -rf /tmp/pg_repack.tgz /tmp/pg_repack-ver_${PG_REPACK_VERSION}

# Append our internal IT root CA to the system CA bundle. The final image is
# ubi-micro and has no shell/tooling, so build the combined bundle here.
COPY 2022-IT-Root-CA.pem /tmp/2022-IT-Root-CA.pem
RUN cat /tmp/2022-IT-Root-CA.pem >> /etc/pki/tls/certs/ca-bundle.crt

ENV GOPATH=/go \
    GO111MODULE=on \
    GOPROXY=https://proxy.golang.org \
    HOME=/go \
    PATH=$PATH:/go/bin

# follow Red Hat / OpenShift ecosystem convention and use uid 1001 and gid 0
RUN install -d -m 0775 -o 1001 -g 0 /go /go/src /go/src/app
USER 1001:0
WORKDIR /go/src/app

COPY --chown=1001:0 go.mod go.sum     /go/src/app/

RUN go mod download

COPY --chown=1001:0 dev/kafka/secrets/ca.crt /opt/kafka/
COPY --chown=1001:0 dev/database/secrets/pgca.crt /opt/postgresql/

EXPOSE 8080

FROM devimg AS testimg

RUN go install github.com/swaggo/swag/cmd/swag@v1.16.4 && \
    go install gotest.tools/gotestsum@v1.13.0 && \
    curl -sSfL https://golangci-lint.run/install.sh \
    | sh -s -- -b $(go env GOPATH)/bin v2.15.0

FROM devimg AS buildimg

# Dev and test mount the checkout, which keeps their image layers independent of source edits.
COPY --chown=1001:0 dev/scripts              /go/src/app/dev/scripts
COPY --chown=1001:0 main.go                  /go/src/app/
COPY --chown=1001:0 turnpike                 /go/src/app/turnpike
COPY --chown=1001:0 platform                 /go/src/app/platform
COPY --chown=1001:0 scripts                  /go/src/app/scripts
COPY --chown=1001:0 database_admin           /go/src/app/database_admin
COPY --chown=1001:0 docs                     /go/src/app/docs
COPY --chown=1001:0 evaluator                /go/src/app/evaluator
COPY --chown=1001:0 aggregator               /go/src/app/aggregator
COPY --chown=1001:0 listener                 /go/src/app/listener
COPY --chown=1001:0 tasks                    /go/src/app/tasks
COPY --chown=1001:0 base                     /go/src/app/base
COPY --chown=1001:0 manager                  /go/src/app/manager
COPY --chown=1001:0 VERSION                  /go/src/app/

RUN go build -v main.go

# libs to be copied into runtime
RUN mkdir -p /go/lib64 && \
    ldd /go/src/app/main /usr/bin/pg_repack \
    | awk '/=>/ {print $3}' \
    | sort -u \
    | while read lib ; do \
        ln -v -t /go/lib64/ -s $lib ; \
    done

# ---------------------------------------
# runtime image with only necessary stuff
FROM ${RUNIMG} AS runtimeimg

RUN mkdir -m 0775 /go

ENV HOME=/go \
    XDG_CACHE_HOME=/tmp

# copy root ca certs so we can access https://logs.us-east-1.amazonaws.com/
COPY --from=buildimg /etc/pki/tls/certs/ca-bundle.crt /etc/pki/tls/certs/

# FIPS dependencies
COPY --from=buildimg /etc/crypto-policies/ /etc/crypto-policies/
COPY --from=buildimg /usr/lib64/.lib* /usr/lib64/
COPY --from=buildimg /usr/lib64/libssl* /usr/lib64/
COPY --from=buildimg /usr/lib64/ossl-modules/ /usr/lib64/ossl-modules/
COPY --from=buildimg --chown=0:0 --chmod=0555 /usr/bin/pg_repack /usr/bin/

# copy libs needed by main
COPY --from=buildimg /go/lib64/* /lib64/

COPY --chown=1001:0 go.sum                     /go/src/app/
COPY --chown=1001:0 scripts                    /go/src/app/scripts
COPY --chown=1001:0 tasks/sql_job/sql          /go/src/app/tasks/sql_job/sql
COPY --chown=1001:0 database_admin/*.sh        /go/src/app/database_admin/
COPY --chown=1001:0 database_admin/*.sql       /go/src/app/database_admin/
COPY --chown=1001:0 database_admin/schema      /go/src/app/database_admin/schema
COPY --chown=1001:0 database_admin/migrations  /go/src/app/database_admin/migrations
COPY --chown=1001:0 docs/v3/openapi.json       /go/src/app/docs/v3/
COPY --chown=1001:0 docs/admin/openapi.json    /go/src/app/docs/admin/
COPY --chown=1001:0 VERSION                    /go/src/app/

COPY --from=buildimg --chown=1001:0 /go/src/app/main /go/src/app/

USER 1001:0
WORKDIR /go/src/app

EXPOSE 8080
