# Reports the state of the host and changes nothing.
missing=
for tool in systemctl flock gzip runuser useradd ${ready:+curl}; do
	command -v "$tool" >/dev/null || missing="$missing $tool"
done
echo "missing=${missing# }"
echo "machine=$(uname -m)"
[ -z "$missing" ] || exit 0
echo "current=$(readlink "/opt/$name/current")"
echo "active=$(systemctl is-active "$name")"
echo "unit=$(systemctl show -p LoadState --value "$name")"
[ -x "/opt/$name/$version/$name" ] && echo uploaded=yes
if [ -z "$config" ] || [ -f "$config" ]; then echo config=yes; fi
case $(systemctl show -p ExecStart --value "$name") in
*"path=/opt/$name/current/$name "*) echo managed=yes ;;
esac
exit 0
