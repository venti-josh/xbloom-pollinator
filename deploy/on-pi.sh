#!/bin/bash
# The part of deploy.sh that runs on the Pi. It is not meant to be run by hand.
#
#   on-pi.sh judge                          reads /api/status from standard input:
#                                           0 a restart is harmless, 3 the machine is
#                                           in use, 4 it is not clear
#   on-pi.sh install FOLDER VERSION GO_ON   as root: installs what deploy.sh copied
#                                           to FOLDER; GO_ON is yes or no
set -u

# Tests put these under a folder of their own.
root=${POLLINATOR_TEST_ROOT-}
program=$root/usr/local/bin/pollinator
unit=$root/etc/systemd/system/pollinator.service
lock=$root/run/pollinator-deploy.lock
# It is there while the installed program has not been seen to work, so that the
# program kept as .previous is always one that has.
unproven=$program.unproven
here=http://127.0.0.1
tries=90 # a second each: the Pi Zero is slow

say() { printf '%s\n' "$*" || true; }
die() { say "$*" >&2; exit 1; }
get() { curl -fsS --max-time 5 "$here$1" 2>/dev/null; }

judge() {
	local status
	status=$(cat)
	case $status in
	*'"machine":"brewing"'* | *'"machine":"paused"'* | *'"machine":"awaiting confirm"'* | *'"machine":"armed"'* | *'"machine":"loading"'*)
		return 3 ;;
	*'"link":"connecting"'* | *'"machine":"saving presets"'* | *'"cancel":true'*)
		return 4 ;;
	*'"link":"connected"'*'"machine":"unknown"'*)
		return 4 ;;
	*'"link":"'*'"cancel":false'*)
		return 0 ;;
	esac
	return 4
}

# stage copies a file to where it will be needed, under the name TO.new, and has
# it on the card before anything points to it: stage FROM TO MODE.
stage() {
	# One left by a power cut can be the same file as .previous: see back.
	rm -f "$2.new"
	cp "$1" "$2.new" && chmod "$3" "$2.new" && sync "$2.new" && return
	rm -f "$2.new"
	return 1
}

# put replaces a file in one step.
put() { stage "$@" && mv -f "$2.new" "$2"; }

# back makes TO the file FROM again. It takes no room on the card.
back() { rm -f "$2.new" && ln "$1" "$2.new" && mv -f "$2.new" "$2"; }

# answers waits until WANT answers: a version, or any. TRIES are a second apart.
answers() {
	local want=$1 tries=$2 i
	for ((i = 0; i < tries; i++)); do
		sleep 1
		if [ "$want" = any ]; then
			get /api/status >/dev/null && return 0
		else
			case $(get /api/version) in *"\"version\":\"$want\""*) return 0 ;; esac
		fi
	done
	return 1
}

process() { systemctl show --property MainPID --value pollinator; }

# works waits for a version to answer, and looks again after a while: one that
# crashes is started again by systemd, and could answer both times.
works() {
	local first
	answers "$1" "$tries" || return 1
	first=$(process)
	sleep 10
	answers "$1" 5 && [ "$(process)" = "$first" ]
}

restart() {
	systemctl daemon-reload && systemctl enable --quiet pollinator && systemctl restart pollinator
}

# room checks that the card holds what is copied, and 10 MB more.
room() {
	local file bytes need=10240 free
	for file in "$@"; do
		[ -e "$file" ] || continue
		bytes=$(wc -c <"$file") || return 1
		need=$((need + bytes / 1024 + 1))
	done
	free=$(df -Pk "${program%/*}" | awk 'NR == 2 { print $4 }')
	[ "${free:-0}" -ge "$need" ]
}

install_new() {
	local version=$2 go_on=$3 verdict=0
	folder=$1 # not local: tidy needs it after this function
	case $folder in /tmp/pollinator.?*) ;; *) die "on-pi.sh: $folder is not a folder of deploy.sh" ;; esac
	trap tidy EXIT

	# One at a time: an install that goes on after its connection was lost must
	# not undo a later one. The lock ends with this script, however it ends.
	exec 9>"$lock" || die "Could not make the file $lock. Nothing was changed."
	flock -n 9 || die "Another installation is still running on the Pi. Wait a few minutes. Nothing was changed."

	# Before anything is changed: this file runs on this Pi, and is the right one.
	chmod 755 "$folder/pollinator"
	[ "$("$folder/pollinator" --version 2>/dev/null)" = "$version" ] || die "The new program does not run on this computer. Nothing was changed."
	getent group bluetooth >/dev/null || die "This computer has no bluetooth group, so BlueZ is probably missing (sudo apt install bluez). Nothing was changed."
	mkdir -p "${program%/*}" "${unit%/*}" || die "Could not make the folders. Nothing was changed."
	room "$folder/pollinator" "$program" || die "There is not enough room on the Pi's memory card. Nothing was changed."

	if ! id -u pollinator >/dev/null 2>&1; then
		say "Creating the user pollinator."
		useradd --system --user-group --home-dir /var/lib/pollinator --no-create-home --shell /usr/sbin/nologin pollinator || die "Could not create the user."
	fi

	# A new Raspberry Pi OS can come with Bluetooth switched off. It stays on after
	# this, also after a restart of the Pi.
	if ! rfkill unblock bluetooth; then
		say "Could not switch Bluetooth on. If the page does not find the machine, see \"When something is wrong\" in the README." >&2
	fi

	# systemd runs this, so a lost connection does not end it. But its terminal is
	# gone then, and writing there must not end it either.
	trap '' HUP INT TERM PIPE
	# All that takes room comes first, so that a full card changes nothing.
	if ! stage "$folder/pollinator" "$program" 755 || ! stage "$folder/pollinator.service" "$unit" 644 || ! keep; then
		rm -f "$program.new" "$unit.new"
		die "The new files could not be written. Nothing was changed."
	fi

	# deploy.sh has asked already, but building, a password and copying take time.
	if systemctl is-active --quiet pollinator; then
		get /api/status | judge || verdict=$?
		if [ "$verdict" -ne 0 ] && { [ "$verdict" -eq 3 ] || [ "$go_on" != yes ]; }; then
			rm -f "$program.new" "$unit.new"
			[ "$verdict" -ne 3 ] || die "The machine is brewing or has a recipe loaded. Nothing was changed."
			die "It is not clear whether the machine is brewing. Nothing was changed. Look at it, then use --unclear-ok to go on."
		fi
	fi

	if ! touch "$unproven" || ! mv -f "$program.new" "$program"; then
		rm -f "$program.new" "$unit.new"
		die "The new program could not be put in place. The present one is still there."
	fi
	if mv -f "$unit.new" "$unit" && sync && restart && works "$version"; then
		rm -f "$unproven"
		say "Version $version runs on the Pi."
		return 0
	fi

	say "The new version did not come up, or not for long. The end of its log:" >&2
	journalctl -u pollinator -n 20 --no-pager >&2 || true
	[ -e "$program.previous" ] || die "There is no earlier version to put back. It is left installed, and keeps trying to start."
	# This restarts without asking about a brew. The version that would have to
	# answer does not, or crashes, so there would be nobody to cancel one either.
	# If it still runs, it cancels what is loaded as it stops, and a brew that
	# pours goes on.
	back "$program.previous" "$program" || die "The previous version could not be put back."
	if [ -e "$unit.previous" ]; then
		back "$unit.previous" "$unit" || die "The previous unit could not be put back."
	fi
	sync
	if restart && answers any "$tries"; then
		rm -f "$unproven"
		die "The previous version is back and runs."
	fi
	die "The previous version was put back but does not answer either."
}

# tidy removes what deploy.sh copied, which may have lost its connection.
tidy() {
	cd / && rm -f "$folder/pollinator" "$folder/pollinator.service" "$folder/on-pi.sh" && rmdir "$folder"
}

# keep makes copies of the present program and unit, if they are known to work.
keep() {
	[ -e "$program" ] && [ ! -e "$unproven" ] || return 0
	put "$program" "$program.previous" 755 || return 1
	[ ! -e "$unit" ] || put "$unit" "$unit.previous" 644
}

case ${1-} in
judge) judge ;;
install)
	[ $# -eq 4 ] || die "on-pi.sh: wrong arguments"
	install_new "$2" "$3" "$4"
	;;
*) die "on-pi.sh is a part of deploy.sh" ;;
esac
