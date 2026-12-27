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
journal=$root/etc/systemd/journald.conf.d/pollinator.conf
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

# put replaces a file in one step: put FROM TO MODE.
put() {
	cp "$1" "$2.new" && chmod "$3" "$2.new" && mv -f "$2.new" "$2"
}

# answers waits until the program that is asked for answers.
answers() {
	local want=$1 i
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

restart() {
	systemctl daemon-reload && systemctl enable --quiet pollinator && systemctl restart pollinator
}

install_new() {
	local folder=$1 version=$2 go_on=$3 verdict=0
	# Before anything is changed: this file runs on this Pi, and is the right one.
	chmod 755 "$folder/pollinator"
	[ "$("$folder/pollinator" --version 2>/dev/null)" = "$version" ] || die "The new program does not run on this computer. Nothing was changed."
	getent group bluetooth >/dev/null || die "This computer has no bluetooth group, so BlueZ is probably missing (sudo apt install bluez). Nothing was changed."

	if ! id -u pollinator >/dev/null 2>&1; then
		say "Creating the user pollinator."
		useradd --system --user-group --home-dir /var/lib/pollinator --no-create-home --shell /usr/sbin/nologin pollinator || die "Could not create the user."
	fi

	# deploy.sh has asked already, but building and a password take time.
	if systemctl is-active --quiet pollinator; then
		get /api/status | judge || verdict=$?
		case $verdict in
		0) ;;
		3) die "The machine is brewing or has a recipe loaded. Nothing was changed." ;;
		*) [ "$go_on" = yes ] || die "It is not clear whether the machine is brewing. Nothing was changed. Look at it, then use --unclear-ok to go on." ;;
		esac
	fi

	# From here to the end a closed laptop must not leave this half done.
	trap '' HUP INT TERM PIPE
	mkdir -p "${program%/*}" "${unit%/*}" "${journal%/*}" || die "Could not make the folders."
	if [ -e "$program" ] && [ ! -e "$unproven" ]; then
		put "$program" "$program.previous" 755 || die "Could not keep the present program. Nothing was changed."
		if [ -e "$unit" ]; then
			put "$unit" "$unit.previous" 644 || die "Could not keep the present unit. Nothing was changed."
		fi
	fi
	if [ ! -e "$journal" ]; then
		put "$folder/journald.conf" "$journal" 644 && systemctl restart systemd-journald || say "Could not move the log to memory. This does no harm."
	fi
	if touch "$unproven" && put "$folder/pollinator" "$program" 755 && put "$folder/pollinator.service" "$unit" 644 && sync && restart && answers "$version"; then
		rm -f "$unproven"
		say "Version $version runs on the Pi."
		return 0
	fi

	say "The new version did not come up. The end of its log:" >&2
	journalctl -u pollinator -n 20 --no-pager >&2 || true
	[ -e "$program.previous" ] || die "There is no earlier version to put back. It is left installed, and keeps trying to start."
	put "$program.previous" "$program" 755 || die "The previous version could not be put back."
	if [ -e "$unit.previous" ]; then
		put "$unit.previous" "$unit" 644 || die "The previous unit could not be put back."
	fi
	sync
	if restart && answers any; then
		rm -f "$unproven"
		die "The previous version is back and runs."
	fi
	die "The previous version was put back but does not answer either."
}

case ${1-} in
judge) judge ;;
install)
	[ $# -eq 4 ] || die "on-pi.sh: wrong arguments"
	install_new "$2" "$3" "$4"
	;;
*) die "on-pi.sh is a part of deploy.sh" ;;
esac
