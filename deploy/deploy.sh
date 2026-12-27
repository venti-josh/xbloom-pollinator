#!/bin/bash
# Builds xBloom Pollinator for a Raspberry Pi Zero and installs it there, or
# updates it. It never restarts it while the machine is brewing, and puts the
# previous version back if the new one does not come up. It can be run again at
# any time.
set -euo pipefail

usage() {
	cat <<'END'
usage: deploy/deploy.sh [--unclear-ok] [--url URL] HOST

  HOST          the Pi as ssh knows it: xbloom.local, user@xbloom.local or a name
                from your ssh config
  --unclear-ok  go on if it can't be told whether the machine is brewing. Look at
                the machine first. While it is known to brew this changes nothing.
  --url URL     where the page is, if not at http:// and the host name that ssh
                uses for HOST
END
}

fail() { printf '%s\n' "$*" >&2; exit 1; }

go_on=no url='' host=''
while [ $# -gt 0 ]; do
	case $1 in
	-h | --help) usage; exit 0 ;;
	--unclear-ok) go_on=yes ;;
	--url)
		[ $# -gt 1 ] || { usage >&2; exit 2; }
		url=$2
		shift
		;;
	-*) usage >&2; exit 2 ;;
	*)
		[ -z "$host" ] || { usage >&2; exit 2; }
		host=$1
		;;
	esac
	shift
done
[ -n "$host" ] || { usage >&2; exit 2; }

deploy=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source=$(dirname "$deploy")
if [ -z "$url" ]; then
	name=$(ssh -G -- "$host" | awk '$1 == "hostname" { print $2; exit }') || true
	[ -n "$name" ] || fail "ssh does not know the host $host."
	url=http://$name
fi
url=${url%/}

build='' remote=''
clean() {
	if [ -n "$build" ]; then
		rm -f -- "$build/pollinator"
		rmdir -- "$build" || true
	fi
	if [ -n "$remote" ]; then
		# shellcheck disable=SC2029 # remote is checked below
		ssh -- "$host" "cd '$remote' && rm -f pollinator pollinator.service on-pi.sh && cd / && rmdir '$remote'" 2>/dev/null || true
	fi
}
trap clean EXIT

# 1. Not during a brew.
code=0
state=$(ssh -- "$host" 'systemctl is-active pollinator') || code=$?
[ "$code" -ne 255 ] || fail "Could not reach $host over ssh."
case $state in
inactive | failed | unknown | activating)
	echo "xBloom Pollinator is not running on the Pi, so there is nothing to interrupt."
	;;
*)
	verdict=0
	{ curl -4 -fsS --max-time 10 "$url/api/status" || true; } | bash "$deploy/on-pi.sh" judge || verdict=$?
	case $verdict in
	0) ;;
	3) fail "The machine is brewing or has a recipe loaded. Wait for it or cancel it, then try again. Nothing was changed." ;;
	*)
		[ "$go_on" = yes ] || fail "It is not clear whether the machine is brewing: $url/api/status gave no plain answer. Nothing was changed. Look at the machine, then use --unclear-ok to go on."
		echo "It is not clear whether the machine is brewing. Going on, as asked."
		;;
	esac
	;;
esac

# 2. Build. The time makes the version one of its own, so that an answer from the
# program that is there now can't be taken for one from the new.
version=$(git -C "$source" describe --always --dirty 2>/dev/null || echo unknown)
version=$version-$(date -u +%Y%m%d%H%M%S)
case $version in *[!A-Za-z0-9._-]*) fail "The version $version has unexpected characters." ;; esac
echo "Building version $version."
build=$(mktemp -d)
(cd "$source" && GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$build/pollinator" ./cmd/pollinator)

# 3. Copy.
folder=$(ssh -- "$host" 'mktemp -d /tmp/pollinator.XXXXXXXX')
case $folder in
/tmp/pollinator.*[!A-Za-z0-9]*) fail "The Pi gave an unexpected folder name." ;;
/tmp/pollinator.????????) remote=$folder ;;
*) fail "The Pi gave an unexpected folder name." ;;
esac
echo "Copying."
scp -q -- "$build/pollinator" "$deploy/pollinator.service" "$deploy/on-pi.sh" "$host:$remote/"

# 4. Install and restart. With -t, sudo can ask for a password. systemd owns the
# install, so it goes on if the connection is lost. systemd-run says 255 if a
# signal ended the install, which is what ssh says for a lost connection.
echo "Installing. This takes a minute or two."
code=0
# shellcheck disable=SC2029 # all three are checked above
ssh -t -- "$host" "sudo systemd-run --quiet --collect --wait --pipe bash '$remote/on-pi.sh' install '$remote' '$version' '$go_on'; code=\$?; [ \$code -ne 255 ] || code=1; exit \$code" || code=$?
if [ "$code" -eq 255 ]; then
	remote='' # the Pi may still need the files, and removes them itself
	fail "Lost the connection. The Pi may still be finishing, or putting the previous version back. In a few minutes, check $url/api/version. The new version is $version."
fi
[ "$code" -eq 0 ] || fail "The new version was not installed: see above."

# 5. Ask from here too.
for _ in 1 2 3 4 5; do
	case $(curl -4 -fsS --max-time 10 "$url/api/version" || true) in
	*"\"version\":\"$version\""*)
		echo "Done. The page is at $url"
		exit 0
		;;
	esac
	sleep 2
done
fail "The new version runs on the Pi, but this computer can't reach it at $url."
