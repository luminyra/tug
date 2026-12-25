# Unpacks the binary from standard input. It gets its name when it is whole.
set -eu
umask 022
dir=/opt/$name/$version
mkdir -p "$dir"
trap 'rm -f "$dir/upload.$$"' EXIT
gzip -dc >"$dir/upload.$$"
chmod 755 "$dir/upload.$$"
mv "$dir/upload.$$" "$dir/$name"
