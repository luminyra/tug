# Switches to the version, and back if it does not start. It goes on when the
# connection breaks, so that the host is never left halfway.
set -eu
umask 022
trap '' HUP PIPE
say() { echo "$*" 2>/dev/null || true; }
fail() { echo "$*" >&2 || true; exit 1; }

cd "/opt/$name"
exec 9>lock
flock -n 9 || fail "another deployment of $name is running"
case "$version" in
	sha256-*)
		[ -x "$version/$name" ] && printf '%s  %s\n' "${version#sha256-}" "$version/$name" | sha256sum -c --status - ||
			fail "missing or mismatched binary for $name $version"
		;;
esac

id "$name" >/dev/null 2>&1 ||
	useradd --system --no-create-home --home-dir "/var/lib/$name" --shell /usr/sbin/nologin "$name"
[ -z "$config" ] || runuser -u "$name" -- test -r "$config" ||
	fail "the user $name cannot read $config; run: chgrp $name $config && chmod 640 $config"

# The unit is part of the version, so its arguments change and go back with it.
cat >"$version/$name.service" <<UNIT
# Written by tug for $name $version. Use systemctl edit $name for changes.
[Unit]
Description=$name $version
Wants=network-online.target
After=network-online.target

[Service]
Type=notify
User=$name
EnvironmentFile=-/etc/$name/$name.env
ExecStart=/opt/$name/$version/$name $args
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

unit=/etc/systemd/system/$name.service
switch() {
	ln -sfn "$1" next
	mv -T next current
	ln -sfn "/opt/$name/current/$name.service" "$unit"
	systemctl daemon-reload
}

# start returns once the service has told systemd that it is ready, and has
# then run for 5 more seconds.
start() {
	systemctl reset-failed "$name" 2>/dev/null || true
	systemctl restart "$name" || return 1
	pid=$(systemctl show -p MainPID --value "$name")
	sleep 5
	[ "$pid" != 0 ] && [ "$(systemctl show -p MainPID --value "$name")" = "$pid" ]
}

previous=$(readlink current || true)
switch "$version"
if start; then
	systemctl enable --quiet "$name"
	say "$name $version is running${previous:+, after $previous}"
	exit 0
fi

{
	echo "$name $version did not start and stay up. Its last log lines:"
	journalctl -u "$name" -n 15 --no-pager -o cat | sed 's/^/    /'
} >&2 || true
if [ -z "$previous" ]; then
	systemctl stop "$name"
	rm current "$unit"
	systemctl daemon-reload
	fail "It was stopped, since no version ran before."
elif [ "$previous" = "$version" ]; then
	fail "It is the version that was there before, so it was left as it is."
fi
switch "$previous"
start || fail "$previous is back in place, but does not stay up either."
fail "$previous is running again."
