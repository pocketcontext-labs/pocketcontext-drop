#!/usr/bin/env bash
# Uses only the disposable GitHub-hosted KVM runner prepared by the workflow.
set -euo pipefail
[[ "${GITHUB_ACTIONS:-}" == true && "${RUNNER_ENVIRONMENT:-}" == github-hosted ]]
test -c /dev/kvm
for path in /etc/drop /etc/nibrunner /var/lib/nibrunner /usr/local/bin/drop /run/drop-node-manifest-probe.sock; do
    test ! -e "$path"
done
root=/opt/drop-node-probe-test
guest=/var/lib/nibrunner/guest
assets="$RUNNER_TEMP/nib-assets"
mkdir -p "$assets"
(
    cd "$assets"
    base=https://github.com/pocketcontext-labs/pocketcontext-nibrunner/releases/download/v2026.11.22
    for file in checksums.txt nibrunnerd-linux-x64 rootfs.ext4 vmlinux manifest.json; do
        curl -fsSL --retry 3 "$base/$file" -o "$file"
    done
    sha256sum --ignore-missing -c checksums.txt
)
sudo install -d "$guest" "$root" /etc/drop /etc/nibrunner /etc/systemd/system/drop-agent.service.d
sudo install -m 755 bin/drop /usr/local/bin/drop
sudo install -m 755 bin/agent-test "$root/agent-test"
sudo install -m 755 "$assets/nibrunnerd-linux-x64" /usr/local/bin/nibrunnerd
sudo install -m 644 "$assets"/{manifest.json,rootfs.ext4,vmlinux} "$guest/"
if test -d /sys/kernel/mm/ksm; then
    echo 2 | sudo tee /sys/kernel/mm/ksm/run
    test "$(cat /sys/kernel/mm/ksm/pages_shared)" = 0
fi
sudo useradd --create-home --shell /usr/sbin/nologin nibrunner-jailer
grep -q '^nibrunner-jailer:' /etc/subuid
grep -q '^nibrunner-jailer:' /etc/subgid
sudo tee /etc/nibrunner/config.toml >/dev/null <<'TOML'
max_apps = 1
lifecycle_hook_timeout_seconds = 10
max_concurrent_vm_starts = 1
[cron]
max_jobs_per_app = 1
time_zone = "UTC"
[host_security]
allow_active_smt = true
[paths]
state_dir = "/var/lib/nibrunner"
runtime_dir = "/run/nibrunner"
snapshot_dir = "/var/lib/nibrunner/snapshots"
guest_image_dir = "/var/lib/nibrunner/guest"
desired_state_file = "/var/lib/nibrunner/desired.json"
versions_file = "/var/lib/nibrunner/versions.json"
[artifacts]
store_url = "/var/lib/nibrunner/artifact-store"
[volumes]
backend = "local-file"
storage_prefix = "volumes"
[exports]
store_url = "/var/lib/nibrunner/export-store"
staging_dir = "/var/lib/nibrunner/exports"
[network]
denied_egress_addresses_v4 = []
denied_egress_addresses_v6 = []
TOML
printf '%s\n' '#include <stdio.h>' 'int main(void) { puts("{\"name\":\"KVM fixture\"}"); return 0; }' |
    cc -x c - -static -Os -o "$RUNNER_TEMP/valid"
printf '%s\n' 'int main(void) { return 0; }' | cc -x c - -static -Os -o "$RUNNER_TEMP/invalid"
sudo install -m 644 "$RUNNER_TEMP"/{valid,invalid} "$root/"
sudo install -m 600 /dev/null /etc/drop/aws.env
sudo install -m 600 /dev/null /etc/drop/agent.env
printf 'test-only\n' | sudo tee /etc/drop/agent.secret >/dev/null
sudo install -m 644 deploy/walter-aws/drop-agent.service deploy/node-probe/{drop-node-manifest-probe.socket,drop-node-manifest-probe@.service} /etc/systemd/system/
# Keep the agent's actual device, cgroup, namespace and syscall restrictions.
# Its test entry point starts a real agent with synthetic control plane and storage.
sudo tee /etc/systemd/system/drop-agent.service.d/test.conf >/dev/null <<UNIT
[Service]
Type=oneshot
EnvironmentFile=/etc/drop/aws.env
ExecStart=
ExecStart=$root/agent-test -test.run ^TestManagedNodeProbeKVM$ -test.v
Environment=DROP_TEST_NODE_PROBE_KVM_DIR=$root
Restart=no
TimeoutStartSec=210s
UNIT
sudo systemctl daemon-reload
sudo systemctl start drop-node-manifest-probe.socket
test "$(stat -c '%U:%G:%a' /run/drop-node-manifest-probe.sock)" = root:root:600
trap 'sudo journalctl -b --no-pager -u drop-agent -u "drop-node-manifest-probe@*.service"' EXIT
sudo systemctl start drop-agent.service
sudo journalctl -b --no-pager -u drop-agent | grep -F -- '--- PASS: TestManagedNodeProbeKVM'
