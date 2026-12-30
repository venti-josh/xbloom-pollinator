#!/bin/bash
# Tests deploy.sh against a pretend Pi: stubs of ssh, scp, curl, go and the
# system's commands, in a temporary folder. Nothing is built, and no other
# computer is contacted. Run it with: bash deploy/deploy_test.sh
set -u

deploy=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
top=$(mktemp -d)
trap 'rm -rf -- "${top:?}"' EXIT
mkdir "$top/bin"

stub() { { echo '#!/bin/bash'; cat; } >"$top/bin/$1"; chmod +x "$top/bin/$1"; }
# T is the folder of the test that is running.
stub ssh <<'END'
echo "ssh $*" >>"$T/calls"
case $1 in -G) echo "user someone"; echo "hostname pi.example"; exit ;; esac
[ -e "$T/no-ssh" ] && exit 255
while [ "$1" != -- ]; do shift; done
[ "$2" = "the pi" ] || { echo "wrong host: $2" >&2; exit 255; }
shift 2
# When the connection drops, the shell on the other side ends with all it runs.
# Only what systemd owns goes on.
case $* in
*"on-pi.sh' install"*)
	if [ -e "$T/drop" ]; then
		case $* in *systemd-run*) bash -c "$*" ;; esac
		exit 255
	fi
	;;
esac
# Like the real one, it hands one line to a shell on the other side.
exec bash -c "$*"
END
# Runs a command as a service gets it: nothing of the caller's environment, the
# root folder, the usual umask. T and the test's folder are for the stubs.
stub systemd-run <<'END'
echo "systemd-run $*" >>"$T/calls"
options=
while case $1 in --*) true ;; *) false ;; esac; do options="$options $1"; shift; done
[ "$options" = " --quiet --collect --wait --pipe" ] || { echo "options:$options" >&2; exit 64; }
cd / && umask 022
service() { env -i PATH="$PATH" T="$T" POLLINATOR_TEST_ROOT="$POLLINATOR_TEST_ROOT" "$@"; }
if [ -e "$T/drop" ]; then
	rm "$T/drop"
	service "$@" >"$T/left-alone" 2>&1 </dev/null &
	exit 1
fi
# The real one gives 255 for a service that a signal ended.
[ ! -e "$T/killed" ] || exit 255
service "$@"
END
stub scp <<'END'
echo "scp $*" >>"$T/calls"
files=()
for a; do case $a in -*) ;; *) files+=("$a") ;; esac; done
last=$((${#files[@]} - 1))
to=${files[$last]#the pi:}
unset "files[$last]"
cp "${files[@]}" "$to"
END
stub curl <<'END'
url=${!#}
echo "curl $url" >>"$T/calls"
[ -e "$T/running" ] || exit 7
case $url in
http://pi.example/*) [ ! -e "$T/no-web" ] || exit 6 ;;
http://127.0.0.1/*) [ ! -e "$T/status-on-pi" ] || cp "$T/status-on-pi" "$T/status" ;;
*) exit 6 ;;
esac
case $url in
*/api/status) cat "$T/status" ;;
*/api/version) echo "{\"version\":\"$(cat "$T/running")\"}" ;;
esac
END
stub go <<'END'
echo "go GOOS=$GOOS GOARCH=$GOARCH GOARM=$GOARM CGO_ENABLED=$CGO_ENABLED" >>"$T/calls"
[ -e "$T/no-build" ] && exit 1
while [ $# -gt 0 ]; do
	case $1 in
	-ldflags) version=${2##*main.version=}; shift ;;
	-o) out=$2; shift ;;
	esac
	shift
done
[ -e "$T/wrong-cpu" ] && version=other
printf '#!/bin/bash\necho %s\n' "$version" >"$out"
END
stub systemctl <<'END'
echo "systemctl $*" >>"$T/calls"
case $* in
"is-active pollinator") if [ -e "$T/running" ]; then echo active; else echo inactive; exit 3; fi ;;
"is-active --quiet pollinator") [ -e "$T/running" ] ;;
"restart pollinator")
	rm -f "$T/running"
	[ -e "$T/etc/systemd/system/pollinator.service" ] || exit 5
	version=$("$T/usr/local/bin/pollinator" --version)
	if [ -e "$T/broken" ] && [ "$version" != old ]; then exit 0; fi
	echo "$version" >"$T/running"
	pid=$(($(cat "$T/pid" 2>/dev/null || echo 100) + 1))
	echo "$pid" >"$T/pid"
	;;
"show --property MainPID --value pollinator") cat "$T/pid" ;;
esac
END
stub sudo <<'END'
exec "$@"
END
stub getent <<'END'
[ ! -e "$T/no-bluez" ]
END
stub rfkill <<'END'
echo "rfkill $*" >>"$T/calls"
[ ! -e "$T/no-rfkill" ]
END
stub id <<'END'
[ -e "$T/user" ]
END
stub useradd <<'END'
echo "useradd $*" >>"$T/calls"
touch "$T/user"
END
stub sleep <<'END'
# While this file is there, nothing moves on the Pi, for 10 s at most.
for ((i = 0; i < 200; i++)); do
	[ -e "$T/hold" ] || break
	touch "$T/holding"
	/bin/sleep 0.05
done
[ "$i" -lt 200 ] || rm -f "$T/hold"
# The new version answers, and then crashes. systemd starts it again.
if [ "$1" = 10 ] && [ -e "$T/crashes" ] && [ "$(cat "$T/running")" != old ]; then
	if [ "$(cat "$T/crashes")" = for-good ]; then rm "$T/running"; else echo 999 >"$T/pid"; fi
fi
END
# macOS has no flock. This one takes the same lock, on the file that is open.
stub flock <<'END'
[ "$1" = -n ] || exit 64
exec perl -e 'use Fcntl ":flock"; open(my $f, ">&=", $ARGV[0]) or exit 66; exit(flock($f, LOCK_EX | LOCK_NB) ? 0 : 1)' "$2"
END
stub df <<'END'
echo "Filesystem 1024-blocks Used Available Capacity Mounted on"
if [ -e "$T/full" ]; then echo "/dev/root 1000000 999000 1000 99% /"; else echo "/dev/root 1000000 1000 999000 1% /"; fi
END
stub cp <<'END'
to=${!#}
if [ -e "$T/cp-fails" ] && [ "${to##*/}" = "$(cat "$T/cp-fails")" ]; then
	echo half >"$to"
	echo "cp: no space left on device" >&2
	exit 1
fi
exec /bin/cp "$@"
END
for name in sync journalctl; do stub "$name" </dev/null; done

failures=0
bad() { echo "FAIL $test: $*"; failures=$((failures + 1)); }
begin() {
	test=$1
	T="$top/$1 with a space"
	mkdir "$T" "$T/run"
	export T POLLINATOR_TEST_ROOT=$T
	: >"$T/calls"
	echo '{"link":"connected","machine":"idle","cancel":false}' >"$T/status"
}
# installed makes a Pi that runs version "old".
installed() {
	mkdir -p "$T/usr/local/bin" "$T/etc/systemd/system"
	printf '#!/bin/bash\necho old\n' >"$T/usr/local/bin/pollinator"
	chmod +x "$T/usr/local/bin/pollinator"
	echo old unit >"$T/etc/systemd/system/pollinator.service"
	echo old >"$T/running"
	echo 100 >"$T/pid"
	touch "$T/user"
}
run() { # run CODE [ARGUMENT...]
	local want=$1
	shift
	PATH=$top/bin:$PATH bash "$deploy/deploy.sh" "$@" "the pi" >"$T/out" 2>&1
	local got=$?
	[ "$got" = "$want" ] || bad "exit code $got, not $want: $(cat "$T/out")"
	folder_gone
}
# folder_gone checks the folder of the last install.
folder_gone() {
	[ ! -e "$T/hold" ] || return 0 # an install is still using it
	local left
	left=$(sed -n "s|.* bash '\(/tmp/pollinator\.[A-Za-z0-9]*\)/.*|\1|p" "$T/calls" | tail -1)
	[ -z "$left" ] || [ ! -e "$left" ] || bad "$left was left on the Pi"
}
now() { "$T/usr/local/bin/pollinator" --version; }
called() { grep -q -- "$1" "$T/calls"; }
says() { grep -q -- "$1" "$T/out" || bad "does not say \"$1\": $(cat "$T/out")"; }
untouched() {
	[ "$(now)" = old ] || bad "the program was replaced"
	[ "$(cat "$T/running")" = old ] || bad "the old version no longer runs"
	! called "restart pollinator" || bad "it was restarted"
	[ "$(cat "$T/etc/systemd/system/pollinator.service")" = "old unit" ] || bad "the unit was replaced"
	[ ! -e "$T/usr/local/bin/pollinator.unproven" ] || bad "the old version is marked as unproven"
	no_leftovers
}

no_leftovers() {
	local file
	for file in "$T"/usr/local/bin/*.new "$T"/etc/systemd/system/*.new; do
		[ ! -e "$file" ] || bad "$file was left"
	done
}

begin first-run
run 0
called useradd || bad "no user was created"
called "rfkill unblock bluetooth" || bad "Bluetooth was not switched on"
called "GOOS=linux GOARCH=arm GOARM=6 CGO_ENABLED=0" || bad "built for something else"
[ "$(cat "$T/running")" = "$(now)" ] || bad "the new version does not run"
cmp -s "$deploy/pollinator.service" "$T/etc/systemd/system/pollinator.service" || bad "the unit is not installed"
[ ! -e "$T/etc/systemd/journald.conf.d" ] || bad "the Pi's log settings were changed"
no_leftovers
says "Done. The page is at http://pi.example"
first=$(now)
: >"$T/calls"
command sleep 1 # versions differ by the second
test=second-run
run 0
! called useradd || bad "the user was created again"
[ "$(now)" != "$first" ] || bad "not updated"
[ "$("$T/usr/local/bin/pollinator.previous" --version)" = "$first" ] || bad "the previous version was not kept"

for state in brewing paused "awaiting confirm" armed loading; do
	begin "during-$state"
	installed
	echo "{\"link\":\"connected\",\"machine\":\"$state\",\"cancel\":true}" >"$T/status"
	run 1 --unclear-ok
	says "is brewing or has a recipe loaded"
	untouched
done

n=0
for status in \
	'{"link":"connected","machine":"unknown","cancel":true}' \
	'{"link":"connected","machine":"idle","cancel":true}' \
	'{"link":"connecting","machine":"unknown","cancel":false}' \
	'{"link":"connected","machine":"saving presets","cancel":false}' \
	'<html>a router</html>' ''; do
	n=$((n + 1))
	begin "unclear-$n"
	installed
	echo "$status" >"$T/status"
	run 1
	says "not clear"
	untouched
	run 0 --unclear-ok
	[ "$(now)" != old ] || bad "did not go on"
done

begin bluetooth-stays-off
touch "$T/no-rfkill"
run 0
says "Could not switch Bluetooth on"

begin machine-off
installed
echo '{"link":"machine off","machine":"unknown","cancel":false}' >"$T/status"
run 0

begin no-answer
installed
touch "$T/no-web"
run 1
says "not clear"
untouched

begin a-brew-begins-while-it-builds
installed
echo '{"link":"connected","machine":"brewing","cancel":true}' >"$T/status-on-pi"
run 1 --unclear-ok
says "is brewing or has a recipe loaded"
untouched

begin the-new-one-is-broken
installed
touch "$T/broken"
run 1
says "The previous version is back"
[ "$(now)" = old ] && [ "$(cat "$T/running")" = old ] || bad "the old version does not run"
[ "$(cat "$T/etc/systemd/system/pollinator.service")" = "old unit" ] || bad "the old unit is not back"
rm "$T/broken"
run 0
[ "$("$T/usr/local/bin/pollinator.previous" --version)" = old ] || bad "the working version was not kept"

# As after a power cut between installing and checking.
begin cut-off-in-the-middle
installed
cp "$T/usr/local/bin/pollinator" "$T/usr/local/bin/pollinator.previous"
printf '#!/bin/bash\necho unchecked\n' >"$T/usr/local/bin/pollinator"
touch "$T/usr/local/bin/pollinator.unproven"
run 0
[ "$("$T/usr/local/bin/pollinator.previous" --version)" = old ] || bad "a version that was never checked was kept"

for how in once for-good; do
	begin "crashes-$how-soon-after"
	installed
	echo "$how" >"$T/crashes"
	run 1
	says "The previous version is back"
	[ "$(now)" = old ] && [ "$(cat "$T/running")" = old ] || bad "the old version does not run"
done

begin full-card
installed
touch "$T/full"
run 1
says "not enough room"
untouched
rm "$T/full"

for file in pollinator.new pollinator.service.new pollinator.previous.new pollinator.service.previous.new; do
	begin "no-room-for-$file"
	installed
	echo "$file" >"$T/cp-fails"
	run 1
	says "Nothing was changed"
	untouched
	rm "$T/cp-fails"
	run 0
	[ "$("$T/usr/local/bin/pollinator.previous" --version)" = old ] || bad "the working version was not kept"
done

begin lost-connection-and-a-second-install
installed
touch "$T/drop" "$T/hold"
run 1
says "Lost the connection"
says "http://pi.example/api/version"
for _ in $(seq 100); do [ -e "$T/holding" ] && break; command sleep 0.05; done
[ -e "$T/holding" ] || bad "the first install did not go on"
first=$(now)
one=$(sed -n "s|.* bash '\(/tmp/pollinator\.[A-Za-z0-9]*\)/.*|\1|p" "$T/calls")
[ -e "$one/on-pi.sh" ] || bad "the files were taken from under the first install"
: >"$T/calls"
run 1 --unclear-ok
says "Another installation"
[ "$(now)" = "$first" ] || bad "the second install changed the program"
! called "restart pollinator" || bad "the second install restarted it"
rm "$T/hold"
for _ in $(seq 100); do grep -q "runs on the Pi" "$T/left-alone" && break; command sleep 0.05; done
grep -q "runs on the Pi" "$T/left-alone" || bad "the first install did not finish: $(cat "$T/left-alone")"
[ "$(cat "$T/running")" = "$first" ] || bad "the first install's version does not run"
command sleep 1
[ ! -e "$one" ] || bad "$one was left on the Pi"
run 0
[ "$(now)" != "$first" ] || bad "a later install did nothing"

begin killed-on-the-pi
installed
touch "$T/killed"
run 1
says "was not installed"
! grep -q "Lost the connection" "$T/out" || bad "takes it for a lost connection"

# As after a power cut in the middle of going back: the new name and the good copy
# are one file.
begin cut-off-while-going-back
installed
cp "$T/usr/local/bin/pollinator" "$T/usr/local/bin/pollinator.previous"
ln "$T/usr/local/bin/pollinator.previous" "$T/usr/local/bin/pollinator.new"
cp "$T/etc/systemd/system/pollinator.service" "$T/etc/systemd/system/pollinator.service.previous"
ln "$T/etc/systemd/system/pollinator.service.previous" "$T/etc/systemd/system/pollinator.service.new"
printf '#!/bin/bash\necho unchecked\n' >"$T/usr/local/bin/unchecked"
chmod +x "$T/usr/local/bin/unchecked"
mv "$T/usr/local/bin/unchecked" "$T/usr/local/bin/pollinator"
touch "$T/usr/local/bin/pollinator.unproven" "$T/broken"
run 1
says "The previous version is back"
[ "$(now)" = old ] && [ "$(cat "$T/running")" = old ] || bad "the good version was overwritten"
[ "$(cat "$T/etc/systemd/system/pollinator.service")" = "old unit" ] || bad "the good unit was overwritten"

begin first-run-broken
touch "$T/broken"
run 1
says "no earlier version"

for what in no-build no-ssh wrong-cpu no-bluez; do
	begin "$what"
	installed
	touch "$T/$what"
	run 1
	untouched
done

begin not-reachable-from-here
touch "$T/no-web"
run 1
says "runs on the Pi, but this computer can't reach it"

begin another-address
run 1 --url http://elsewhere.example/
called "curl http://elsewhere.example/api/version" || bad "asked another address"

begin wrong-arguments
PATH=$top/bin:$PATH bash "$deploy/deploy.sh" >"$T/out" 2>&1
[ $? = 2 ] || bad "no host was accepted"
PATH=$top/bin:$PATH bash "$deploy/deploy.sh" -oProxyCommand=x >"$T/out" 2>&1
[ $? = 2 ] || bad "an option was taken for a host"

[ "$failures" = 0 ] || exit 1
echo "deploy.sh: all tests pass"
