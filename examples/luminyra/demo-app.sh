# Makes the ward app whose users the other services serve, unless ward has it.
set -eu
ward=http://localhost:18080
ask() { curl -fsS --max-time 10 -H "Authorization: Bearer $TUG_ADMIN_TOKEN" -H 'Content-Type: application/json' "$@"; }
field() { sed -n 's/.*"'"$1"'" *: *"\([^"]*\)".*/\1/p' | head -n 1; }

if [ -n "${TUG_APP:-}" ] && [ -n "${TUG_APP_KEY:-}" ]; then
	ask -o /dev/null "$ward/v1/apps/$TUG_APP" || {
		echo "ward does not have the app that the configurations name. If its database is new: tug down, delete .tug, and tug up" >&2
		exit 1
	}
	exit
fi
app=$(ask -d '{"name":"Demo"}' "$ward/v1/apps" | field appId)
key=$(ask -d '{"readOnly":true}' "$ward/v1/apps/$app/secretKeys" | field secret)
[ -n "$app" ] && [ -n "$key" ] || { echo "ward made no app, or no key for it" >&2; exit 1; }
echo "app=$app"
echo "app_key=$key"
