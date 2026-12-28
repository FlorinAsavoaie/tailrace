# Built by the Dockerfile next to it, which defines rpm_version.

# The binaries are built beforehand, static and stripped, and one of them is for
# another architecture than this machine's.
%global debug_package %{nil}
%global __os_install_post %{nil}

%ifarch x86_64
%global goarch amd64
%endif
%ifarch aarch64
%global goarch arm64
%endif

Name:           tailrace
Version:        %{rpm_version}
Release:        1%{?dist}
Summary:        Makes Tailscale subnet routers share VPC route tables
License:        MIT
URL:            https://github.com/FlorinAsavoaie/tailrace
Source0:        tailrace-linux-amd64
Source1:        tailrace-linux-arm64
Source2:        tailrace.service
Source3:        tailrace.default
Source4:        tailrace.preset
Source5:        tailrace.sysctl
Source6:        LICENSE
ExclusiveArch:  x86_64 aarch64
BuildRequires:  systemd-rpm-macros
# Comes from the repository of Tailscale, which has to be set up before.
Requires:       tailscale
%{?systemd_requires}

%description
A daemon for Tailscale subnet routers on EC2. Several routers share the work of
connecting VPC route tables to the tailnet, and stand in for each other.

Configure it in /etc/default/tailrace. It doesn't run before that.

%prep
cp -p %{SOURCE6} .

%install
install -D -p -m 0755 %{_sourcedir}/tailrace-linux-%{goarch} %{buildroot}%{_bindir}/tailrace
install -D -p -m 0644 %{SOURCE2} %{buildroot}%{_unitdir}/tailrace.service
install -D -p -m 0644 %{SOURCE3} %{buildroot}%{_sysconfdir}/default/tailrace
install -D -p -m 0644 %{SOURCE4} %{buildroot}%{_presetdir}/50-tailrace.preset
install -D -p -m 0644 %{SOURCE5} %{buildroot}%{_sysctldir}/90-tailrace.conf

%post
%systemd_post tailrace.service

%preun
%systemd_preun tailrace.service

%postun
# Restarting only the daemon doesn't hand anything over.
%systemd_postun_with_restart tailrace.service

%files
%license LICENSE
%{_bindir}/tailrace
%{_unitdir}/tailrace.service
%{_presetdir}/50-tailrace.preset
%{_sysctldir}/90-tailrace.conf
# Often there before the package, because cloud-init wrote it.
%config(noreplace) %{_sysconfdir}/default/tailrace
