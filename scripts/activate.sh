# Switches to the version, and back if it does not stay up. It goes on when
# the connection breaks, so that the host is never left halfway.
set -eu
umask 022
trap '' HUP PIPE
say() { echo "$*" 2>/dev/null || true; }
fail() { echo "$*" >&2 || true; exit 1; }

cd "/opt/$name"
exec 9>lock
flock -n 9 || fail "another deployment of $name is running"

if [ "$(systemctl show -p LoadState --value "$name")" = not-found ]; then
	id "$name" >/dev/null 2>&1 ||
		useradd --system --no-create-home --home-dir "/var/lib/$name" --shell /usr/sbin/nologin "$name"
	[ -z "$config" ] || runuser -u "$name" -- test -r "$config" ||
		fail "the user $name cannot read $config; run: chgrp $name $config && chmod 640 $config"
	cat >"/etc/systemd/system/$name.service" <<UNIT
# Written by tug, which does not change it again. Use systemctl edit $name.
[Unit]
Description=$name
Wants=network-online.target
After=network-online.target

[Service]
Type=exec
User=$name
EnvironmentFile=-/etc/$name/$name.env
ExecStart=/opt/$name/current/$name $args
Restart=always
RestartSec=2
TimeoutStopSec=60
StateDirectory=$name
NoNewPrivileges=yes
PrivateTmp=yes
ProtectHome=yes
ProtectSystem=strict

[Install]
WantedBy=multi-user.target
UNIT
	systemctl daemon-reload
fi

switch() {
	ln -sfn "$1" next
	mv -T next current
}

# start restarts the service and waits until the same process of the given
# version has run for 10 seconds and is ready. It gives up after $timeout
# seconds, or when systemd had to start the service again for the third time.
start() {
	systemctl reset-failed "$name" 2>/dev/null || true
	systemctl restart "$name" || return 1
	pid=0 seconds=0 stable=0
	while [ $seconds -lt "$timeout" ]; do
		sleep 1
		seconds=$((seconds + 1)) stable=$((stable + 1))
		[ "$(systemctl show -p NRestarts --value "$name")" -lt 3 ] || return 1
		now=$(systemctl show -p MainPID --value "$name")
		if [ "$now" = 0 ] || [ "$now" != "$pid" ]; then
			pid=$now stable=0
		elif [ $stable -ge 10 ] && [ "$(readlink "/proc/$pid/exe")" = "/opt/$name/$1/$name" ]; then
			[ -n "$ready" ] || return 0
			curl -fsS -m 2 -o /dev/null "$ready" 2>/dev/null && return 0
		fi
	done
	return 1
}

previous=$(readlink current || true)
switch "$version"
if start "$version"; then
	systemctl enable --quiet "$name"
	say "$name $version is running${previous:+, after $previous}"
	exit 0
fi

{
	echo "$name $version did not stay up${ready:+ and answer $ready}. Its last log lines:"
	journalctl -u "$name" -n 15 --no-pager -o cat | sed 's/^/    /'
} >&2 || true
if [ -z "$previous" ]; then
	systemctl stop "$name"
	rm current
	fail "It was stopped, since no version ran before."
elif [ "$previous" = "$version" ]; then
	fail "It is the version that was there before, so it was left as it is."
fi
switch "$previous"
start "$previous" || fail "$previous is back in place, but does not stay up either."
fail "$previous is running again."
