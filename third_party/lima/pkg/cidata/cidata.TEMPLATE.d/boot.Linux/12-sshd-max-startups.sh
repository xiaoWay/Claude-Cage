#!/bin/sh

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

# The host opens many short SSH sessions at once when an instance starts
# (port forwards, file sharing, plugins and readiness checks). With the
# default MaxStartups 10:30:100, sshd randomly drops new connections once ten
# are unauthenticated, and the host sees "exit status 255".
# On systemd guests using AF_VSOCK (such as Apple Virtualization on macOS),
# incoming SSH connections are accepted by systemd-ssh-generator's
# sshd-vsock.socket, whose default PollLimitBurst=50 / PollLimitIntervalSec=30s
# freezes accept() for up to 30 seconds after 50 startup connections, causing
# the first guest plugin (e.g. cage-plugin) to fail with exit status 255 or EOF.

set -eux

if [ -d /etc/ssh/sshd_config.d ]; then
	conf=/etc/ssh/sshd_config.d/10-max-startups.conf
	want="MaxStartups 64:30:128"
	if [ "$(cat "$conf" 2>/dev/null || true)" != "$want" ]; then
		echo "$want" >"$conf"
		if [ -f /sbin/openrc-run ]; then
			if [ -f /etc/init.d/ssh ]; then
				rc-service --ifstarted ssh reload
			elif [ -f /etc/init.d/sshd ]; then
				rc-service --ifstarted sshd reload
			fi
		elif command -v systemctl >/dev/null 2>&1; then
			if systemctl -q is-active ssh; then
				systemctl reload ssh
			elif systemctl -q is-active sshd; then
				systemctl reload sshd
			fi
		fi
	fi
fi

if command -v systemctl >/dev/null 2>&1 && [ -d /etc/systemd/system ]; then
	vsock_dir=/etc/systemd/system/sshd-vsock.socket.d
	vsock_conf="$vsock_dir/10-poll-limit.conf"
	vsock_want='[Socket]
PollLimitIntervalSec=0
PollLimitBurst=0
MaxConnections=256'
	if [ "$(cat "$vsock_conf" 2>/dev/null || true)" != "$vsock_want" ]; then
		mkdir -p "$vsock_dir"
		printf '%s\n' "$vsock_want" >"$vsock_conf"
		systemctl daemon-reload || true
	fi
fi
