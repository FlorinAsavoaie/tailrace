# Packages the binaries of make build for Amazon Linux 2023. Use make rpm.

FROM amazonlinux:2023.12.20261217.0@sha256:420626b3a88df1e5f87b9edb925aabe5ba35d1637b7ada340221f84895b61586 AS base

FROM base AS build
RUN dnf install -y rpm-build systemd-rpm-macros
WORKDIR /src
COPY LICENSE deploy/systemd/tailrace.service deploy/rpm/ dist/tailrace-linux-* ./
ARG RPM_VERSION
# Nothing is compiled here, so one machine can do it for both architectures.
RUN set -e; \
    for arch in x86_64 aarch64; do \
      rpmbuild -bb --target "$arch" --define "_sourcedir $PWD" --define "_rpmdir /rpm" \
        --define '_rpmfilename tailrace%{dist}.%%{ARCH}.rpm' --define "rpm_version $RPM_VERSION" tailrace.spec; \
    done

# A package that can't be installed isn't worth having.
FROM base AS test
COPY --from=build /rpm/ /rpm/
RUN curl -fsSL --retry 5 -o /etc/yum.repos.d/tailscale.repo https://pkgs.tailscale.com/stable/amazon-linux/2023/tailscale.repo
RUN set -e; \
    dnf install -y "/rpm/tailrace.amzn2023.$(uname -m).rpm"; \
    rpm --verify tailrace; \
    tailscale version; \
    systemctl is-enabled tailrace; \
    systemd-analyze verify tailrace.service; \
    TAILRACE_DYNAMODB_TABLE=x tailrace check-config; \
    rc=0; tailrace check-config || rc=$?; test "$rc" = 1

FROM scratch
COPY --from=test /rpm/ /
