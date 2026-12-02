# slinit man pages.
#
# Source is markdown; rendered to roff via go-md2man (pinned as a Go tool
# in go.mod, so no system dependency beyond the Go toolchain itself).
#
# Usage:
#   make            render all pages
#   make install    install under $(DESTDIR)$(MANDIR)
#   make clean      remove rendered output

PREFIX  ?= /usr/local
MANDIR  ?= $(PREFIX)/share/man

MD2MAN  ?= go tool github.com/cpuguy83/go-md2man/v2

PAGES_8 = \
	slinit.8 \
	slinit-runner.8 \
	slinit-inetd.8 \
	slinitctl.8 \
	slinit-check.8 \
	slinit-monitor.8 \
	slinit-shutdown.8 \
	slinit-checkpath.8 \
	slinit-init-maker.8 \
	slinit-mount.8 \
	slinit-nuke.8 \
	slinit-seedrng.8 \
	slinit-coredump.8 \
	slinit-start-stop-daemon.8 \
	slinit-supervise-daemon.8 \
	slinit-fstab-decode.8 \
	slinit-fstabinfo.8 \
	slinit-mountinfo.8 \
	slinit-einfo.8 \
	slinit-binfmt.8 \
	slinit-sysctl.8 \
	slinit-cgtop.8 \
	slinit-logouthookd.8 \
	slinit-sysusers.8 \
	slinit-tmpfiles.8 \
	slinit-supports.8 \
	slinit-journalctl.8 \
	slinit-killall5.8 \
	slinit-journald.8 \
	slinit-journal-migrate.8 \
	slinit-machinectl.8 \
	slinit-nspawn.8 \
	slinit-immortal-convert.8 \
	slinit-openrc-convert.8 \
	slinit-runit-convert.8 \
	slinit-systemd-convert.8 \
	slinit-sysvinit-convert.8 \
	slinit-getty.8 \
	slinit-watchdogd.8 \
	slinit-logind.8 \
	slinit-timedated.8 \
	slinit-hostnamed.8 \
	slinit-localed.8 \
	slinit-systemd1-env.8 \
	rc-service.8 \
	rc-update.8 \
	rc-status.8

PAGES_7 = slinit-resource.7

PAGES_5 = slinit-service.5

PAGES_1 = slinit-shell-var.1 slinit-svc-value.1 slinit-notify.1 slinit-hostnamectl.1 slinit-timedatectl.1 slinit-localectl.1 slinit-loginctl.1 \
	slinit-coredumpctl.1 slinit-inhibit.1 slinit-detect-virt.1 slinit-cat.1 slinit-escape.1 slinit-delta.1 slinit-ac-power.1

PAGES   = $(PAGES_8) $(PAGES_7) $(PAGES_5) $(PAGES_1)

# Aliases installed as symlinks pointing at slinit-shutdown.8.
# These mirror the symlinks the binary itself ships with, so
# `man reboot` (etc.) lands on the right page.
SHUTDOWN_ALIASES = slinit-reboot.8 slinit-halt.8 slinit-poweroff.8 slinit-soft-reboot.8

# Same idea in section 1: the binaries are slinit-hostnamectl and
# slinit-timedatectl, and the pages are named after them like every
# other page here, but operators type the systemd name. Installing the
# compat name as a symlink keeps `man hostnamectl` working with one
# source file per tool — there used to be two divergent pages for each.
COMPAT_ALIASES_1 = hostnamectl.1 timedatectl.1 localectl.1 loginctl.1

all: $(PAGES)

%.8: %.8.md
	$(MD2MAN) -in $< -out $@

%.7: %.7.md
	$(MD2MAN) -in $< -out $@

%.5: %.5.md
	$(MD2MAN) -in $< -out $@

%.1: %.1.md
	$(MD2MAN) -in $< -out $@

install: $(PAGES)
	install -d $(DESTDIR)$(MANDIR)/man8
	install -m644 $(PAGES_8) $(DESTDIR)$(MANDIR)/man8/
	for alias in $(SHUTDOWN_ALIASES); do \
		ln -sf slinit-shutdown.8 $(DESTDIR)$(MANDIR)/man8/$$alias; \
	done
	install -d $(DESTDIR)$(MANDIR)/man7
	install -m644 $(PAGES_7) $(DESTDIR)$(MANDIR)/man7/
	install -d $(DESTDIR)$(MANDIR)/man5
	install -m644 $(PAGES_5) $(DESTDIR)$(MANDIR)/man5/
	install -d $(DESTDIR)$(MANDIR)/man1
	install -m644 $(PAGES_1) $(DESTDIR)$(MANDIR)/man1/
	for alias in $(COMPAT_ALIASES_1); do \
		ln -sf slinit-$$alias $(DESTDIR)$(MANDIR)/man1/$$alias; \
	done

clean:
	rm -f $(PAGES)

.PHONY: all install clean
