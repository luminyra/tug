# Reports the state of the host and changes nothing.
missing=
for tool in systemctl flock gzip runuser useradd; do
	command -v "$tool" >/dev/null || missing="$missing $tool"
done
echo "missing=${missing# }"
echo "machine=$(uname -m)"
[ -z "$missing" ] || exit 0
echo "current=$(readlink "/opt/$name/current")"
echo "active=$(systemctl is-active "$name")"
echo "unit=$(systemctl show -p LoadState --value "$name")"
[ "$(readlink "/etc/systemd/system/$name.service")" = "/opt/$name/current/$name.service" ] && echo managed=yes
[ -x "/opt/$name/$version/$name" ] && echo uploaded=yes
case "$version" in
	sha256-*) digest=$(sha256sum "/opt/$name/$version/$name" 2>/dev/null) && echo "digest=${digest%% *}" ;;
esac
if [ -z "$config" ] || [ -f "$config" ]; then echo config=yes; fi
exit 0
