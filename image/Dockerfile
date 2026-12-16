ARG OLLAMA_VERSION=0.40.22
ARG OLLAMA_SHA_AMD64=6145ff43ff5238ad5ff4ddec271f45ab87e6f068dd6be8c288b95417e78c4bc2
ARG OLLAMA_SHA_ARM64=4bb660af9bfc4314f88ee6645860b95c261be56a1c8eaf1614cc97330dbaad1a
ARG MCP_S3_VERSION=1.5.1
ARG MCP_S3_SHA_AMD64=456ab1798289f1aefca565b1c45e8618c75fa6d736a40466654df2414e645ae3
ARG MCP_S3_SHA_ARM64=c698765c1488091f945a691ada7aae4e08d16da08ced6b590c41e446775c6b0b
# NOTE: there is deliberately no OPS_REPO/OPS_BRANCH here. `ops` takes the source
# of the tasks it downloads during this build from the binary (the Trustant fork
# embeds trustable-ai/openserverless-task). Both variables still override that
# default, so declaring them is how an image ends up on the wrong fork. At run
# time OPS_ROOT selects the tasks of this repository. See spec/start.md.
# WHY: VM setup reads these exact values too, so image and development installs
# cannot drift back to the upstream Milvus MCP or a floating branch.
ARG MILVUS_MCP_REPO=https://github.com/trustable-ai/mcp-server-milvus.git
ARG MILVUS_MCP_REF=a7e624f3057a0d739528bca3ed92504943224ceb
ARG GH_VERSION=2.107.0
ARG GH_SHA_AMD64=3ff57ee1d323cf8ccb836f8fa4e59b9490aec0ebf596478e90f2ddd796bbb270
ARG GH_SHA_ARM64=2aa49071b5cc4665ae6f3af7d513f874fa9a648daf0aa4107f0630444ffbca1f

########################################################## ops-build
FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS ops-build
ARG TARGETARCH
WORKDIR /src/ops
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
COPY ops-prereq-error.patch /tmp/ops-prereq-error.patch
# Rebuild the fork's release snapshot with the corrected go-git dependency.
# The source hash covers the embedded task source, branch and release version.
RUN set -eu ;\
    curl -fsSL -o /tmp/ops.tar.gz \
        https://codeload.github.com/trustable-ai/openserverless-cli/tar.gz/bcb9d40abe909747c2c39531f1fbc59923745192 ;\
    echo 'df51b6b240b1f2684252988b6c5bd95d691c7c1bee2e37e8226b275391ae1644  /tmp/ops.tar.gz' | sha256sum -c - ;\
    tar -xzf /tmp/ops.tar.gz --strip-components=1 ;\
    git apply /tmp/ops-prereq-error.patch ;\
    GOTOOLCHAIN=local go get github.com/go-git/go-git/v5@v5.19.3 ;\
    printf '%s\n' \
        '31bc7cba6a248f9ce01fd682f8091a6bfb0c3730f31639e6245ab3385ac1cfba  go.mod' \
        'bd055ef89df24a25610edcb65fcf4d8868650a288cd9c7e648e044d01f914889  go.sum' | sha256sum -c - ;\
    GOTOOLCHAIN=local go mod verify ;\
    GOTOOLCHAIN=local go test -mod=readonly -vet=off -run '^TestFailedPrerequisiteKeepsInstalledVersion$' . ;\
    GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH="${TARGETARCH}" \
        go build -trimpath -buildvcs=false -mod=readonly -o /out/ops ./cmd/ops/

########################################################## loader
FROM ubuntu:24.04 AS loader
ARG TARGETARCH
ARG OLLAMA_VERSION
ARG OLLAMA_SHA_AMD64
ARG OLLAMA_SHA_ARM64

# install ollama
# The base image already runs as root; this intermediate stage never ships.
# WHY ca-certificates: curl only recommends it, and --no-install-recommends
# would otherwise leave the HTTPS download below without a trust store.
# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl zstd

# WHY not ollama.com/install.sh: it is an unversioned script piped into a root
# shell. The release archive of the pinned version is verified instead; update
# both checksums (sha256sum.txt of the release) together with OLLAMA_VERSION.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN set -eu ;\
    case "${TARGETARCH}" in \
        amd64) sha="${OLLAMA_SHA_AMD64}" ;; \
        arm64) sha="${OLLAMA_SHA_ARM64}" ;; \
        *) echo "unsupported architecture ${TARGETARCH}" >&2 ; exit 1 ;; \
    esac ;\
    curl -fsSL -o /tmp/ollama.tar.zst \
        "https://github.com/ollama/ollama/releases/download/v${OLLAMA_VERSION}/ollama-linux-${TARGETARCH}.tar.zst" ;\
    echo "${sha}  /tmp/ollama.tar.zst" | sha256sum -c - ;\
    tar --zstd -xf /tmp/ollama.tar.zst -C /usr/local ;\
    echo "OLLAMA_VERSION=${OLLAMA_VERSION}" >>/etc/environment

########################################################## stage1-root
FROM ubuntu:24.04 AS stage1-root
ARG TARGETARCH
ARG MILVUS_MCP_REPO
ARG MILVUS_MCP_REF
ARG GH_VERSION
ARG GH_SHA_AMD64
ARG GH_SHA_ARM64
ARG MCP_S3_VERSION
ARG MCP_S3_SHA_AMD64
ARG MCP_S3_SHA_ARM64
# pipefail: a failing download feeding a pipe must fail the build. The stages
# below inherit this shell.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# collecting
COPY --from=loader /etc/environment /etc/environment
COPY --from=loader /usr/local/bin/ollama /usr/local/bin/ollama
COPY --from=loader /usr/local/lib/ollama/*.so* /usr/local/lib/ollama/
# Ollama starts this runner as a subprocess when loading models.
COPY --from=loader /usr/local/lib/ollama/llama-server /usr/local/lib/ollama/

ENV DEBIAN_FRONTEND=noninteractive
# WHY no apt version pins (DL3008): the base image is a floating ubuntu:24.04, so
# `pkg=version` pins stop resolving as soon as the archive supersedes them.
# hadolint ignore=DL3008
RUN \
    apt-get update && \
    apt-get install -y --no-install-recommends \
        locales ca-certificates gnupg git sudo curl jq less vim lsof libatomic1 \
        tini openssh-server supervisor iputils-ping inetutils-telnet ripgrep \
        python-is-python3 python3-pip python3-pytest python3-dotenv \
        postgresql-client-16 redis-tools rclone  && \
    curl -fsSL -o /tmp/nodesource.key https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key && \
    gpg --show-keys --with-colons /tmp/nodesource.key >/tmp/nodesource.fpr && \
    grep -q '^fpr:::::::::6F71F525282841EEDAF851B42F59B5F99B1BE0B4:' /tmp/nodesource.fpr && \
    install -d -m 0755 /etc/apt/keyrings && \
    gpg --dearmor -o /etc/apt/keyrings/nodesource.gpg /tmp/nodesource.key && \
    rm -f /tmp/nodesource.key /tmp/nodesource.fpr && \
    echo "deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_24.x nodistro main" \
        > /etc/apt/sources.list.d/nodesource.list && \
    apt-get update && apt-get -y install --no-install-recommends nodejs && \
    rm -rf /var/lib/apt/lists/*

RUN \
    echo "en_US.UTF-8 UTF-8" > /etc/locale.gen && \
    locale-gen en_US.UTF-8 && \
    update-locale LANG=en_US.UTF-8 LANGUAGE=en_US.UTF-8 LC_ALL=en_US.UTF-8

# Install the official GitHub CLI from a checked release. WHY: managed account
# state is isolated at runtime, but VM and pod must execute the same verified
# client without inheriting a floating distro package.
RUN set -eu ;\
    case "${TARGETARCH}" in \
        amd64) GH_SHA="${GH_SHA_AMD64}" ;; \
        arm64) GH_SHA="${GH_SHA_ARM64}" ;; \
        *) echo "unsupported GitHub CLI architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac ;\
    GH_ARCHIVE="gh_${GH_VERSION}_linux_${TARGETARCH}.tar.gz" ;\
    curl -fsSL -o "/tmp/${GH_ARCHIVE}" \
        "https://github.com/cli/cli/releases/download/v${GH_VERSION}/${GH_ARCHIVE}" ;\
    echo "${GH_SHA}  /tmp/${GH_ARCHIVE}" | sha256sum -c - ;\
    tar -C /tmp -xzf "/tmp/${GH_ARCHIVE}" ;\
    install -m 0755 "/tmp/gh_${GH_VERSION}_linux_${TARGETARCH}/bin/gh" /usr/local/bin/gh ;\
    rm -rf "/tmp/${GH_ARCHIVE}" "/tmp/gh_${GH_VERSION}_linux_${TARGETARCH}" ;\
    gh --version


# Keep the upstream Milvus CLI pinned in /usr/local/bin. WHY: app launch replaces
# ~/.local/bin/milvus_cli with a configured wrapper and must not follow a
# floating package or overwrite the package-managed implementation.
# installing lsp: ts py, mcp: postgres, redis, milvus, mongodb, cli: milvus
# WHY the `mcp<2` constraint: postgres-mcp, redis-mcp-server, and mcp-server-milvus
# declare an open (or absent) upper bound on the MCP SDK (`mcp[cli]>=1.5.0` /
# `>=1.9.4`), but all three still import `mcp.server.fastmcp`, which mcp 2.x
# renamed to `mcp.server.mcpserver`. Left unpinned they resolve mcp 2.x and die
# at import, which surfaces only as a silent "7/9 servers connected" in
# OpenCode. Keep this in step with setup.sh.
# WHY the pglast override: postgres-mcp 0.3.0 pins pglast==7.2.0, which was
# deleted from PyPI (only 7.20+ remain); 7.21 keeps the same 7.x API (issue #24).
# $extra is deliberately unquoted: it holds several uv arguments.
# hadolint ignore=SC2086
RUN set -eu ;\
    echo 'pglast==7.21' > /tmp/uv-overrides.txt ;\
    uv_version=0.13.16 ;\
    uv_sha256=dfc0f16c69c46a5c94a153d6f77c36705a272dbb98b0ec6ce5dcfc0d6bf3742a ;\
    curl -fsSL -o /tmp/uv-install.sh "https://astral.sh/uv/${uv_version}/install.sh" ;\
    echo "${uv_sha256}  /tmp/uv-install.sh" | sha256sum -c - ;\
    env UV_INSTALL_DIR="/usr/bin" INSTALLER_NO_MODIFY_PATH=1 sh /tmp/uv-install.sh ;\
    rm /tmp/uv-install.sh ;\
    for tool in \
        milvus-cli==1.2.1 \
        'python-lsp-server[yapf]' \
        'postgres-mcp==0.3.0|--with|mcp<2|--overrides|/tmp/uv-overrides.txt' \
        'redis-mcp-server==0.5.1|--with|mcp<2' \
        "git+${MILVUS_MCP_REPO}@${MILVUS_MCP_REF}|--with|mcp<2" ;\
    do \
        spec="${tool%%|*}" ;\
        extra="" ;\
        if [ "$tool" != "$spec" ] ; then \
            extra="$(echo "$tool" | cut -d'|' -f2- | tr '|' ' ')" ;\
        fi ;\
        env \
        UV_TOOL_BIN_DIR=/usr/local/bin \
        UV_TOOL_DIR=/opt/uv/tools \
        UV_CACHE_DIR=/opt/uv/cache \
        UV_PYTHON_PREFERENCE=only-system \
        UV_LINK_MODE=hardlink \
        uv tool install --python /usr/bin/python3 $extra "$spec" ;\
    done ;\
    # Fail the build on an import-time break rather than shipping a server that
    # only fails once a user launches an app (see the constraint note above).
    for probe in "postgres-mcp:postgres_mcp" \
                 "redis-mcp-server:src.main" \
                 "mcp-server-milvus:mcp_server_milvus" ;\
    do \
        /opt/uv/tools/"${probe%%:*}"/bin/python -c "import ${probe#*:}" \
        || { echo "FATAL: ${probe%%:*} fails at import" >&2 ; exit 1 ; } ;\
    done ;\
    rm -f /tmp/uv-overrides.txt

COPY openserverless-mcp /tmp/openserverless-mcp
COPY trustant-react-mcp /tmp/trustant-react-mcp
# The language server needs the JavaScript tsserver shipped with TypeScript 6.
# --allow-scripts approves the dependency install scripts of tsx and
# mongodb-mcp-server, as setup.sh does (npm 11 warns about unapproved ones).
RUN set -eu ;\
    npm install -g --allow-scripts=esbuild,kerberos,mongodb-client-encryption,ssh2,@modelcontextprotocol/ext-apps \
        typescript-language-server@6.1.0 typescript@6.0.3 tsx@4.23.16 mongodb-mcp-server@3.6.0 ;\
    npm pack --pack-destination /tmp /tmp/openserverless-mcp ;\
    npm install -g /tmp/openserverless-mcp-*.tgz ;\
    npm pack --pack-destination /tmp /tmp/trustant-react-mcp ;\
    npm install -g /tmp/trustant-react-mcp-*.tgz ;\
    rm -rf /tmp/openserverless-mcp /tmp/openserverless-mcp-*.tgz /tmp/trustant-react-mcp /tmp/trustant-react-mcp-*.tgz ;\
    rm -rf /var/lib/apt/lists/* ;\
    npm cache clean --force ;\
    ARCH="$(dpkg --print-architecture)" ;\
    case "$ARCH" in \
        amd64) sha="${MCP_S3_SHA_AMD64}" ;; \
        arm64) sha="${MCP_S3_SHA_ARM64}" ;; \
        *) echo "unsupported architecture $ARCH" >&2 ; exit 1 ;; \
    esac ;\
    curl -fsSL -o /tmp/mcp-s3.tar.gz \
        "https://github.com/txn2/mcp-s3/releases/download/v${MCP_S3_VERSION}/mcp-s3_${MCP_S3_VERSION}_linux_${ARCH}.tar.gz" ;\
    echo "${sha}  /tmp/mcp-s3.tar.gz" | sha256sum -c - ;\
    tar -C /usr/local/bin -xzf /tmp/mcp-s3.tar.gz mcp-s3 ;\
    unlink /tmp/mcp-s3.tar.gz

ENTRYPOINT ["tini", "--"]

# build the local part
########################################################## stage2-user
FROM stage1-root AS stage2-user
ARG TARGETARCH

# install cli tools (stage1-root already runs as root)
RUN set -eu ;\
    useradd -d /home/trustant -u 769 -s /bin/bash -m trustant ;\
    echo 'trustant ALL=(ALL:ALL) NOPASSWD: ALL' >>/etc/sudoers

ENV HOME=/home/trustant
WORKDIR /home/trustant
USER 769

COPY --from=ops-build --chown=trustant:trustant /out/ops /home/trustant/.local/bin/ops

RUN set -eu ;\
    sed -e 's/^\(.*\)=\(.*\)/export \1="\2"/'  -e 's/""/"/g' >>$HOME/.bashrc /etc/environment  ;\
    echo "export PATH=\"/home/trustant/.local/bin:/home/trustant/.ops/linux-${TARGETARCH}/bin:/usr/local/bin:/usr/bin:/bin\"" >>$HOME/.bashrc

RUN bash -ic "source $HOME/.bashrc ;  ops -t ; ops -info"

# The tasks of this repository replace the downloaded ones. WHY after the step
# above: with OPS_ROOT set, ops does not download its tools (bun, kubectl...).
# The directory stays writable: `ide prereq` installs its packages there. The
# line in .bashrc is for SSH logins, which do not inherit ENV.
COPY --chown=trustant:trustant oplugins /home/trustant/oplugins
RUN echo 'export OPS_ROOT="/home/trustant/oplugins"' >>$HOME/.bashrc
ENV OPS_ROOT=/home/trustant/oplugins

# TruACP serves the coding UI on :4096 and starts pi-acp/Pi. image.sh builds the
# self-contained JavaScript bundle and pi-acp package before Docker runs and
# stages only the runtime artifacts; source and node_modules must never enter an
# image layer. The separately loaded policy file is pinned with this artifact
# set so managed Pi cannot start without the issue #57 host contract.
COPY --chown=trustant:trustant truacp-runtime/setup.sh /tmp/truacp/setup.sh
COPY --chown=trustant:trustant truacp-runtime/pi.version /tmp/truacp/pi.version
COPY --chown=trustant:trustant truacp-runtime/pi.integrity /tmp/truacp/pi.integrity
COPY --chown=trustant:trustant truacp-runtime/pi-acp-package.tgz /tmp/truacp/pi-acp-package.tgz
COPY --chown=trustant:trustant truacp-runtime/dist-bin/truacp.cjs /tmp/truacp/dist-bin/truacp.cjs
COPY --chown=trustant:trustant truacp-runtime/extensions/trustant-runtime.ts /tmp/truacp/extensions/trustant-runtime.ts
COPY --chown=trustant:trustant truacp-runtime/extensions/requirements.txt /tmp/truacp/extensions/requirements.txt
WORKDIR /tmp/truacp
RUN set -eu ;\
    sh setup.sh ;\
    test -x "$HOME/.local/bin/truacp" ;\
    test -x "$HOME/.local/bin/trustant-acp" ;\
    rm -rf /tmp/truacp
WORKDIR /home/trustant

# workspace
#
# Drop an interactive terminal into the currently-launched app's checkout.
# launch.go's writeCurrentApp rewrites $WORKBENCH_DIR/current on every launch, so
# that file -- not the shell's starting directory -- is the source of truth for
# which app is live. screenshot.sh reads it the same way.
#
# Written as a heredoc rather than an echo of one long line: the previous
# single-line form hid three faults at once (a relative `cat` path that only
# resolved when the shell started in $HOME, an `export PWD` that sets a variable
# the next cd overwrites instead of changing directory, and an error on a fresh
# pod where no app has been launched yet).
#
# .bashrc, not .profile: the terminal spawns `$SHELL -i` (see spec/12-terminal.md),
# which reads .bashrc and never sources the profile files.
RUN set -eu ;\
    mkdir -p /home/trustant/workspace ;\
    cat >>$HOME/.bashrc <<'BASHRC'

# Start in the launched app's checkout, if there is one. Silent otherwise: no
# current app is the normal state on a fresh pod, and `current` can still name an
# app whose checkout has since been removed.
if [ -r "$HOME/workbench/current" ]; then
    __trustant_app="$(tr -d '[:space:]' <"$HOME/workbench/current" 2>/dev/null || true)"
    if [ -n "$__trustant_app" ] && [ -d "$HOME/workbench/$__trustant_app" ]; then
        cd "$HOME/workbench/$__trustant_app" || true
    fi
    unset __trustant_app
fi
BASHRC

########################################################## stage3-app
# start
# start.sh / supervisord must run as root: start.sh chowns $HOME and
# supervisord (user=root) drops privilege per-program. Final user MUST be root,
# so DL3002 is waived. Numeric 0 is root (DL3066).
# hadolint ignore=DL3002
USER 0
RUN \
    if [ -x /usr/local/bin/mcp-s3 ] && [ ! -x /usr/local/bin/mcp-s3-real ]; then \
        mv /usr/local/bin/mcp-s3 /usr/local/bin/mcp-s3-real; \
    fi
COPY mcp-s3 /usr/local/bin/mcp-s3
COPY redis-mcp /usr/local/bin/trustant-redis-mcp
RUN chmod 0755 /usr/local/bin/mcp-s3 /usr/local/bin/trustant-redis-mcp
COPY bin/trustant-$TARGETARCH /usr/local/bin/trustant
COPY supervisord.ini /etc/supervisord.ini
COPY start.sh /usr/local/bin/start.sh
CMD ["/usr/local/bin/start.sh"]

COPY --chown=trustant:trustant env .env
COPY --chown=trustant:trustant trustant.json trustant.json

# Trustant's license, third-party inventory and notices (generated by deps.sh,
# staged into image/ by build.sh / hotfix.sh). See spec/20-legal.md.
COPY LICENSE NOTICE DEPS /usr/share/doc/trustant/

# The final user stays root (see stage3-app above).
WORKDIR /home/trustant
