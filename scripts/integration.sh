#!/bin/sh
# Runs the deployment tests against a disposable Linux host in Docker.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
host=
trap '[ -z "$host" ] || docker rm -f "$host" >/dev/null; rm -r "$tmp"' EXIT
trap 'exit 130' INT TERM
docker build -q -t tug-test-host testdata/host >/dev/null
host=$(docker run -d --privileged --cgroupns=private --tmpfs /run --tmpfs /tmp -p 127.0.0.1::22 tug-test-host)
ssh-keygen -q -t ed25519 -N '' -f "$tmp/key"
for user in deployer nosudo; do
	docker exec -i "$host" sh -c "umask 077; mkdir -p /home/$user/.ssh && cat > /home/$user/.ssh/authorized_keys && chown -R $user /home/$user/.ssh" <"$tmp/key.pub"
done
cat >"$tmp/config" <<CONFIG
Host testhost
  User deployer
Host nosudohost
  User nosudo
Host *
  HostName 127.0.0.1
  Port $(docker port "$host" 22 | sed 's/.*://')
  IdentityFile $tmp/key
  IdentitiesOnly yes
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  LogLevel ERROR
CONFIG
i=0
until ssh -F "$tmp/config" testhost true 2>/dev/null; do
	i=$((i + 1))
	[ $i -lt 30 ] || { echo "the test host does not answer" >&2; exit 1; }
	sleep 1
done
TUG_TEST_SSH_CONFIG=$tmp/config ${GO:-go} test -count=1 -tags=integration -run Integration "$@" .
