#!/bin/bash
# build-vm.sh - Build the QEMU test VM image
# Reuses demo/_cache for Alpine downloads to avoid redundant fetches.
set -euo pipefail

ALPINE_VERSION="3.21"
ALPINE_RELEASE="3.21.6"
ALPINE_ARCH="x86_64"
ALPINE_MIRROR="https://dl-cdn.alpinelinux.org/alpine"
MINIROOTFS_URL="${ALPINE_MIRROR}/v${ALPINE_VERSION}/releases/${ALPINE_ARCH}/alpine-minirootfs-${ALPINE_RELEASE}-${ALPINE_ARCH}.tar.gz"
KERNEL_URL="${ALPINE_MIRROR}/v${ALPINE_VERSION}/releases/${ALPINE_ARCH}/netboot/vmlinuz-virt"
# The lts kernel, for the one case the virt kernel cannot serve:
# linux-virt is built without CONFIG_NUMA, so /sys/devices/system/node
# never exists and 126-numa-mempolicy has nothing to bind to. linux-lts
# has NUMA (and ACPI SRAT parsing), and that case boots it through its
# .d/kernel file; everything else stays on virt. Only the kernel is
# needed — lts builds virtio as modules, so that case reads its result
# over a second UART instead of virtio-serial (see run-tests.sh).
# Pinned: netboot carries only the current build, so when Alpine ships
# a new lts this no longer matches, the fetch is refused, and 126 skips
# naming the reason — update the checksum from the mirror.
KERNEL_LTS_URL="${KERNEL_URL%/*}/vmlinuz-lts"
KERNEL_LTS_SHA256="2f26de528e0a846b24b297e7b8d3ffce5b3510866a8e51197b2ec33abddc3258"   # 6.12.115-0-lts
PACKAGES_URL="${ALPINE_MIRROR}/v${ALPINE_VERSION}/main/${ALPINE_ARCH}"

# nginx, for case 226 (a real daemon started from a systemd .service unit).
# Two packages only: the minirootfs already carries libssl, libcrypto and
# libz, so PCRE is the one shared library nginx adds.
#
# `pcre`, not `pcre2`: nginx on this branch links libpcre.so.1, the
# original PCRE. Shipping pcre2 instead leaves the binary loadable but
# unrelocatable — it dies with "Error relocating /usr/sbin/nginx:
# pcre_free_study: symbol not found" and exit 127, which slinit reports
# as a plain failed start. The 3.23 build does link pcre2, so this pin
# has to be rechecked against `.PKGINFO` whenever ALPINE_VERSION moves.
NGINX_PKG="nginx-1.26.3-r6.apk"
PCRE_PKG="pcre-8.45-r3.apk"

# Headers for building libslinit-mlock.so against musl with the host's
# cc when no musl toolchain is installed (see the mlock block below).
# Pinned by checksum: when Alpine moves musl-dev on, the mirror drops
# this file, the fetch fails, and 125-mlockall skips with a note saying
# so — update both lines from the mirror's current musl-dev.
MUSL_DEV_PKG="musl-dev-1.2.5-r12.apk"
MUSL_DEV_SHA256="0b0357736d51253ddf82a4338378848cfbbe6d695aba60cf7790423670d61b2a"

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(cd "${SCRIPT_DIR}/../.." && pwd)"
CACHE_DIR="${PROJECT_DIR}/demo/_cache"
BUILD_DIR="${SCRIPT_DIR}/_build"
ROOTFS_DIR="${BUILD_DIR}/rootfs"
OUTPUT_DIR="${SCRIPT_DIR}/_output"

mkdir -p "${CACHE_DIR}" "${BUILD_DIR}" "${OUTPUT_DIR}"

# fetch_pinned URL DEST SHA256 — download once into the cache, verify the
# checksum every time. Non-zero (and nothing left at DEST) on a failed
# download or a mismatch: everything fetched this way is optional, and
# the case that needs it skips with the reason instead of the build dying.
fetch_pinned() {
    local url="$1" dest="$2" sum="$3"
    if [ ! -f "$dest" ]; then
        if ! curl -fsSL -o "${dest}.tmp" "$url"; then
            rm -f "${dest}.tmp"
            echo "  note: could not fetch ${url}" >&2
            return 1
        fi
        mv "${dest}.tmp" "$dest"
    fi
    if ! echo "${sum}  ${dest}" | sha256sum -c --status - 2>/dev/null; then
        echo "  note: ${dest##*/} does not match its pinned sha256 (${sum});" >&2
        echo "        a corrupt download, or the mirror has moved on — then update the pin" >&2
        rm -f "$dest"
        return 1
    fi
}

# Download Alpine minirootfs
ROOTFS_TAR="${CACHE_DIR}/alpine-minirootfs-${ALPINE_RELEASE}-${ALPINE_ARCH}.tar.gz"
if [ ! -f "${ROOTFS_TAR}" ]; then
    echo "[1/5] Downloading Alpine minirootfs..."
    curl -fSL -o "${ROOTFS_TAR}.tmp" "${MINIROOTFS_URL}"
    mv "${ROOTFS_TAR}.tmp" "${ROOTFS_TAR}"
else
    echo "[1/5] Using cached Alpine minirootfs"
fi

# Download kernel
KERNEL="${CACHE_DIR}/vmlinuz-virt"
if [ ! -f "${KERNEL}" ]; then
    echo "[2/5] Downloading Alpine virt kernel..."
    curl -fSL -o "${KERNEL}.tmp" "${KERNEL_URL}"
    mv "${KERNEL}.tmp" "${KERNEL}"
else
    echo "[2/5] Using cached kernel"
fi

# Build slinit binaries (static, no CGO for portability).
# The kernel-touching + supervisor helpers are shipped in the VM too so
# their end-to-end behaviour can be exercised against a real /proc/sys,
# binfmt_misc, and process tree — unit tests can't reach those paths.
echo "[3/5] Building slinit binaries (static)..."
cd "${PROJECT_DIR}"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit" ./cmd/slinit
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinitctl" ./cmd/slinitctl
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-check" ./cmd/slinit-check
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-monitor" ./cmd/slinit-monitor
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-runner" ./cmd/slinit-runner
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-inetd" ./cmd/slinit-inetd
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-binfmt" ./cmd/slinit-binfmt
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-sysctl" ./cmd/slinit-sysctl
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-svc-value" ./cmd/slinit-svc-value
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-start-stop-daemon" ./cmd/slinit-start-stop-daemon
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-supervise-daemon" ./cmd/slinit-supervise-daemon
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-fstabinfo" ./cmd/slinit-fstabinfo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-mountinfo" ./cmd/slinit-mountinfo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-mount" ./cmd/slinit-mount
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-getty" ./cmd/slinit-getty
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-einfo" ./cmd/slinit-einfo
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-shell-var" ./cmd/slinit-shell-var
# slinit-shutdown: needed for the reboot(8) flag-surface test and any
# case that inspects `slinit-shutdown --help` output. Not exercised via
# a real syscall inside the guest — --help short-circuits early.
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-shutdown" ./cmd/slinit-shutdown
# slinit-init-maker / slinit-seedrng: exercised by functional tests
# 133 / 134 (bootable-tree generator, seed rotation).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-init-maker" ./cmd/slinit-init-maker
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-seedrng" ./cmd/slinit-seedrng
# slinit-tmpfiles / slinit-sysusers: exercised by functional tests
# 165 / 166 (systemd-tmpfiles/sysusers.d compat helpers).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-tmpfiles" ./cmd/slinit-tmpfiles
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-sysusers" ./cmd/slinit-sysusers
# slinit-detect-virt: 360 (--cvm, --list-cvm).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-detect-virt" ./cmd/slinit-detect-virt
# slinit-cgtop: cgroup v2 top-like viewer (systemd-cgtop equivalent).
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-cgtop" ./cmd/slinit-cgtop
# v2.0.0 → v2.1.12 companions: journal pipeline + self-introspection
# CLI + three legacy-config → slinit converters. Needed by functional
# tests 202+ that exercise the systemd-journalctl parity surface and
# runit/openrc/systemd migration paths.
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-supports" ./cmd/slinit-supports
# slinit-notify: systemd-notify for shell scripts run as sd-notify services.
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-notify" ./cmd/slinit-notify
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-journalctl" ./cmd/slinit-journalctl
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-journald" ./cmd/slinit-journald
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-coredump" ./cmd/slinit-coredump
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-coredumpctl" ./cmd/slinit-coredumpctl
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-runit-convert" ./cmd/slinit-runit-convert
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-openrc-convert" ./cmd/slinit-openrc-convert
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/slinit-systemd-convert" ./cmd/slinit-systemd-convert
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags='-s -w' -o "${BUILD_DIR}/test-bind-unspec" ./tests/functional/probes/bind-unspec

# Prepare rootfs
echo "[4/5] Preparing rootfs..."
rm -rf "${ROOTFS_DIR}"
mkdir -p "${ROOTFS_DIR}"
tar xzf "${ROOTFS_TAR}" -C "${ROOTFS_DIR}"

# nginx + pcre2 for the systemd-unit case. APKs are gzipped tars, so they
# extract straight into the rootfs; the post-install script that would
# normally create the user and chown the tree never runs, so the next
# block does that part by hand.
# Alpine keeps only the newest build of a package in a stable branch, so
# a rebuild (nginx -r4 -> -r5 -> -r6 so far) removes the pinned file and
# the fetch 404s; only the Actions cache kept the vm-image job green
# then, and a fresh checkout could not build the image at all. As in
# demo/build.sh: a pin that is neither cached nor in the index is
# swapped for the package's current build, with a warning so the pin
# can be bumped.
PKG_INDEX=""
for var in PCRE_PKG NGINX_PKG; do
    pinned="${!var}"
    [ -f "${CACHE_DIR}/${pinned}" ] && continue
    [ -n "${PKG_INDEX}" ] || PKG_INDEX=$(curl -fsSL "${PACKAGES_URL}/")
    grep -qF "\"${pinned}\"" <<<"${PKG_INDEX}" && continue
    name=$(sed -E 's/-[0-9][^-]*-r[0-9]+\.apk$//' <<<"${pinned}")
    current=$(grep -oE "\"${name}-[0-9][^\"]*-r[0-9]+\.apk\"" <<<"${PKG_INDEX}" | tr -d '"' | sort -V | tail -1 || true)
    if [ -n "${current}" ]; then
        echo "  WARNING: ${pinned} is gone from the mirror, using ${current}"
        printf -v "${var}" '%s' "${current}"
    fi
done
for pkg in "${PCRE_PKG}" "${NGINX_PKG}"; do
    if [ ! -f "${CACHE_DIR}/${pkg}" ]; then
        echo "  Fetching ${pkg}..."
        curl -fSL -o "${CACHE_DIR}/${pkg}.tmp" "${PACKAGES_URL}/${pkg}"
        mv "${CACHE_DIR}/${pkg}.tmp" "${CACHE_DIR}/${pkg}"
    fi
    tar xzf "${CACHE_DIR}/${pkg}" -C "${ROOTFS_DIR}" 2>/dev/null || true
done
rm -rf "${ROOTFS_DIR}/.PKGINFO" "${ROOTFS_DIR}/.SIGN."* \
       "${ROOTFS_DIR}/.post-install" "${ROOTFS_DIR}/.pre-install" "${ROOTFS_DIR}/.trigger"

if ! grep -q '^nginx:' "${ROOTFS_DIR}/etc/passwd"; then
    echo 'nginx:x:100:101:nginx:/var/lib/nginx:/sbin/nologin' >> "${ROOTFS_DIR}/etc/passwd"
    echo 'nginx:x:101:' >> "${ROOTFS_DIR}/etc/group"
fi
# Not /run/nginx: /run is a tmpfs at runtime, so anything created here is
# wiped at boot. The unit's RuntimeDirectory=nginx creates it instead —
# which is one of the things case 226 exists to prove.
mkdir -p "${ROOTFS_DIR}/var/log/nginx" "${ROOTFS_DIR}/var/lib/nginx/tmp" \
         "${ROOTFS_DIR}/etc/nginx/http.d"
# The package ships /var/lib/nginx as 0750 and relies on a post-install
# chown to the nginx user, which this build cannot do: cpio records root
# for everything (-R 0:0 below), not a per-path owner. Making the tree
# traversable is the part that matters — without it the worker runs as
# nginx, cannot descend into the document root, and answers 403.
chmod 0755 "${ROOTFS_DIR}/var/lib/nginx"
chmod -R a+rX "${ROOTFS_DIR}/var/lib/nginx/html" 2>/dev/null || true
cat > "${ROOTFS_DIR}/etc/nginx/http.d/default.conf" <<'NGINXCONF'
server {
    listen 127.0.0.1:80 default_server;
    root /var/lib/nginx/html;
    location / {
        index index.html;
    }
}
NGINXCONF

# slinit enables the init.d fallback only for directories present at boot;
# without one, 108-openrc-depend-ordering could only ever skip.
mkdir -p "${ROOTFS_DIR}/etc/init.d"
install -m 755 "${BUILD_DIR}/slinit" "${ROOTFS_DIR}/sbin/slinit"
install -m 755 "${BUILD_DIR}/slinitctl" "${ROOTFS_DIR}/usr/bin/slinitctl"
install -m 755 "${BUILD_DIR}/slinit-check" "${ROOTFS_DIR}/usr/bin/slinit-check"
install -m 755 "${BUILD_DIR}/slinit-monitor" "${ROOTFS_DIR}/usr/bin/slinit-monitor"
install -m 755 "${BUILD_DIR}/slinit-coredump" "${ROOTFS_DIR}/usr/bin/slinit-coredump"
install -m 755 "${BUILD_DIR}/slinit-coredumpctl" "${ROOTFS_DIR}/usr/bin/slinit-coredumpctl"
# slinit-runner must sit next to the slinit binary (/sbin): findSlinitRunner
# checks the slinit binary's own directory first. Without it, services
# using apparmor-switch / debug / mlockall silently skip the runner wrap.
install -m 755 "${BUILD_DIR}/slinit-runner" "${ROOTFS_DIR}/sbin/slinit-runner"
# slinit-inetd likewise: findSlinitInetd looks beside the slinit binary
# first, and a service with socket-accept = yes refuses to start without
# it rather than running with the listener on stdio.
install -m 755 "${BUILD_DIR}/slinit-inetd" "${ROOTFS_DIR}/sbin/slinit-inetd"
# The runner preloads libslinit-mlock.so into services with `mlockall =`;
# it looks in <runner prefix>/../lib/slinit, i.e. /lib/slinit for /sbin.
#
# It must be built for the libc of the ROOTFS, not of the host. This
# rootfs is Alpine, so musl — and a comment here used to claim that
# "musl's loader maps glibc's libc.so.6 onto itself", which it does not:
# base Alpine ships ld-musl and libc.musl-x86_64.so.1 and no libc.so.6
# at all. A host-built library therefore carried an unsatisfiable
# DT_NEEDED, ld.so skipped the preload with a warning, and the service
# ran unlocked. 125-mlockall still passed locally and failed in CI,
# which is what a silent preload failure looks like.
#
# musl's own loader answers DT_NEEDED for the names `libc.so` and
# `libc.musl-*.so.1` itself, so either is fine; what is not fine is
# libc.so.6.
MLOCK_CC=""
for cc in musl-gcc x86_64-linux-musl-gcc x86_64-alpine-linux-musl-gcc; do
    if command -v "$cc" >/dev/null 2>&1; then MLOCK_CC="$cc"; break; fi
done
if [ -z "${MLOCK_CC}" ] && command -v zig >/dev/null 2>&1; then
    MLOCK_CC="zig cc -target x86_64-linux-musl"
fi

# No musl toolchain on the host (the usual case outside Debian/Ubuntu,
# where musl-tools is one package away): do what musl-gcc does. musl-gcc
# is not a compiler, it is a specs file that points the host gcc at
# musl's headers and libc instead of the host's. The headers come from
# Alpine's own musl-dev (3.4 MB, pinned below), and the library we link
# against is the image's own /lib/ld-musl-x86_64.so.1 — the exact libc
# the preload will meet in the guest, so DT_NEEDED comes out as its
# soname, libc.musl-x86_64.so.1. -nostdlib keeps every host library and
# startup file out of the link; the result is checked below either way.
if [ -z "${MLOCK_CC}" ] && command -v cc >/dev/null 2>&1; then
    if fetch_pinned "${PACKAGES_URL}/${MUSL_DEV_PKG}" "${CACHE_DIR}/${MUSL_DEV_PKG}" "${MUSL_DEV_SHA256}"; then
        _sys="${BUILD_DIR}/musl-sysroot"
        rm -rf "${_sys}"
        mkdir -p "${_sys}/lib"
        tar xzf "${CACHE_DIR}/${MUSL_DEV_PKG}" -C "${_sys}" usr/include 2>/dev/null || true
        cp "${ROOTFS_DIR}/lib/ld-musl-x86_64.so.1" "${_sys}/lib/"
        ln -sf ld-musl-x86_64.so.1 "${_sys}/lib/libc.musl-x86_64.so.1"
        _gccinc=$(cc -print-file-name=include 2>/dev/null || true)
        _libgcc=$(cc -print-libgcc-file-name 2>/dev/null || true)
        {
            echo '#!/bin/sh'
            printf 'exec cc -nostdinc -isystem %s/usr/include' "${_sys}"
            [ -d "${_gccinc}" ] && printf ' -isystem %s' "${_gccinc}"
            printf ' -nostdlib "$@" -L%s/lib -l:libc.musl-x86_64.so.1' "${_sys}"
            [ -f "${_libgcc}" ] && printf ' %s' "${_libgcc}"
            echo
        } > "${BUILD_DIR}/musl-cc"
        chmod 755 "${BUILD_DIR}/musl-cc"
        [ -f "${_sys}/usr/include/sys/mman.h" ] && MLOCK_CC="${BUILD_DIR}/musl-cc"
    fi
fi

# check_musl_so FILE — refuse a library that is not musl's. A glibc build
# loads nowhere in this image and fails in the guest, far from the cause.
# Two checks: DT_NEEDED names musl's libc and not glibc's, and — when the
# host can run x86_64 — the image's own loader preloads it and runs its
# constructor (an invalid SLINIT_MLOCKALL makes the constructor exit 127
# with its own message, which only happens if it actually ran).
check_musl_so() {
    local so="$1" needed out rc
    if command -v readelf >/dev/null 2>&1; then
        needed=$(readelf -d "$so" 2>/dev/null | awk '/NEEDED/ { print $NF }' | tr -d '[]')
    else
        # No binutils: the names are in .dynstr, plain text in the file.
        needed=$(grep -aoE 'libc\.so\.6|libc\.musl-x86_64\.so\.1' "$so" | sort -u)
    fi
    case " $(echo $needed) " in
        *" libc.so.6 "*) echo "  note: $so needs glibc's libc.so.6" >&2; return 1 ;;
        *" libc.musl-x86_64.so.1 "*|*" libc.so "*) ;;
        *) echo "  note: $so has no musl libc in DT_NEEDED ($needed)" >&2; return 1 ;;
    esac
    # The loader check proves loadability, not libc: musl's ld.so also
    # searches the HOST's /lib, where it would find glibc's libc.so.6 —
    # measured, a glibc build passes it. Hence the DT_NEEDED check first.
    if [ "$(uname -m)" = x86_64 ]; then
        out=$(sh -c 'SLINIT_MLOCKALL=selftest SLINIT_MLOCKALL_PID=$$ exec "$1/lib/ld-musl-x86_64.so.1" --library-path "$1/lib" --preload "$2" "$1/bin/busybox" true' _ "${ROOTFS_DIR}" "$so" 2>&1) && rc=0 || rc=$?
        if [ "$rc" != 127 ] || [ "${out#*bad SLINIT_MLOCKALL=selftest}" = "$out" ]; then
            echo "  note: musl's loader did not run $so's constructor (rc=$rc: $out)" >&2
            return 1
        fi
    fi
}

if [ -n "${MLOCK_CC}" ]; then
    make -s -C "${PROJECT_DIR}/lib/slinit-mlock" clean
    make -s -C "${PROJECT_DIR}/lib/slinit-mlock" CC="${MLOCK_CC}" all
    if check_musl_so "${PROJECT_DIR}/lib/slinit-mlock/libslinit-mlock.so"; then
        install -d "${ROOTFS_DIR}/lib/slinit"
        install -m 644 "${PROJECT_DIR}/lib/slinit-mlock/libslinit-mlock.so" \
            "${ROOTFS_DIR}/lib/slinit/libslinit-mlock.so"
        echo "  libslinit-mlock.so built with ${MLOCK_CC##*/} (musl)"
    else
        echo "  note: libslinit-mlock.so is not a usable musl build; not installed" >&2
    fi
    make -s -C "${PROJECT_DIR}/lib/slinit-mlock" clean
else
    # Deliberately install nothing. A glibc library here would be worse
    # than none: the runner now refuses to start a service whose
    # mlockall it cannot honour, so an absent library is a clear
    # failure, while a wrong one was a silent one. 125-mlockall skips
    # when the library is missing.
    echo "  note: no musl compiler (musl-gcc, zig, or cc + Alpine musl-dev);" >&2
    echo "        skipping libslinit-mlock.so — 125-mlockall will skip." >&2
fi
install -m 755 "${BUILD_DIR}/slinit-binfmt" "${ROOTFS_DIR}/usr/bin/slinit-binfmt"
install -m 755 "${BUILD_DIR}/slinit-sysctl" "${ROOTFS_DIR}/usr/bin/slinit-sysctl"
install -m 755 "${BUILD_DIR}/slinit-svc-value" "${ROOTFS_DIR}/usr/bin/slinit-svc-value"
install -m 755 "${BUILD_DIR}/slinit-start-stop-daemon" "${ROOTFS_DIR}/usr/bin/slinit-start-stop-daemon"
install -m 755 "${BUILD_DIR}/slinit-supervise-daemon" "${ROOTFS_DIR}/usr/bin/slinit-supervise-daemon"
install -m 755 "${BUILD_DIR}/slinit-fstabinfo" "${ROOTFS_DIR}/usr/bin/slinit-fstabinfo"
install -m 755 "${BUILD_DIR}/slinit-mountinfo" "${ROOTFS_DIR}/usr/bin/slinit-mountinfo"
install -m 755 "${BUILD_DIR}/slinit-mount" "${ROOTFS_DIR}/usr/bin/slinit-mount"
# slinit-mount needs autofs, which the virt kernel has only as a module,
# and the minirootfs ships no modules. autofs4.ko comes out of the
# netboot modloop published with the kernel; it is cached beside the
# kernel and taken only when the host can read squashfs (unsquashfs or
# 7z). A module that does not match the cached kernel fails insmod in
# the guest, and the case using it skips; so does a missing one.
MODLOOP="${CACHE_DIR}/modloop-virt"
if [ ! -f "${MODLOOP}" ]; then
    curl -fsSL -o "${MODLOOP}.tmp" "${KERNEL_URL%/*}/modloop-virt" \
        && mv "${MODLOOP}.tmp" "${MODLOOP}" || rm -f "${MODLOOP}.tmp"
fi
#
# efivarfs.ko the same way, for 222-nosystemd-efivarfs-ro: the virt
# kernel builds efivarfs as a module too, so under OVMF the firmware's
# variables are there but the filesystem that exposes them is not, and
# "efivarfs is not mounted read-write" would hold only because it could
# not be mounted at all.
mkdir -p "${ROOTFS_DIR}/lib/slinit-test-modules"
if [ -f "${MODLOOP}" ]; then
    for _mod in fs/autofs/autofs4.ko fs/efivarfs/efivarfs.ko; do
        _ko="${ROOTFS_DIR}/lib/slinit-test-modules/${_mod##*/}"
        if command -v unsquashfs >/dev/null 2>&1; then
            _ml="${BUILD_DIR}/modloop"
            rm -rf "${_ml}"
            unsquashfs -q -d "${_ml}" "${MODLOOP}" "modules/*/kernel/${_mod}" >/dev/null 2>&1 || true
            find "${_ml}" -name "${_mod##*/}" -exec cp {} "${_ko}" \; 2>/dev/null || true
            rm -rf "${_ml}"
        elif command -v 7z >/dev/null 2>&1; then
            7z e -so "${MODLOOP}" "modules/*/kernel/${_mod}" -r > "${_ko}" 2>/dev/null || true
        fi
        [ -s "${_ko}" ] || rm -f "${_ko}"
    done
fi
install -m 755 "${BUILD_DIR}/slinit-getty" "${ROOTFS_DIR}/sbin/slinit-getty"
install -m 755 "${BUILD_DIR}/slinit-einfo" "${ROOTFS_DIR}/usr/bin/slinit-einfo"
install -m 755 "${BUILD_DIR}/slinit-shell-var" "${ROOTFS_DIR}/usr/bin/slinit-shell-var"
install -m 755 "${BUILD_DIR}/slinit-shutdown" "${ROOTFS_DIR}/usr/bin/slinit-shutdown"
install -m 755 "${BUILD_DIR}/slinit-init-maker" "${ROOTFS_DIR}/usr/bin/slinit-init-maker"
install -m 755 "${BUILD_DIR}/slinit-seedrng" "${ROOTFS_DIR}/usr/bin/slinit-seedrng"
install -m 755 "${BUILD_DIR}/slinit-tmpfiles" "${ROOTFS_DIR}/usr/bin/slinit-tmpfiles"
install -m 755 "${BUILD_DIR}/slinit-sysusers" "${ROOTFS_DIR}/usr/bin/slinit-sysusers"
install -m 755 "${BUILD_DIR}/slinit-detect-virt" "${ROOTFS_DIR}/usr/bin/slinit-detect-virt"
install -m 755 "${BUILD_DIR}/slinit-cgtop" "${ROOTFS_DIR}/usr/bin/slinit-cgtop"
install -m 755 "${BUILD_DIR}/slinit-supports" "${ROOTFS_DIR}/usr/bin/slinit-supports"
install -m 755 "${BUILD_DIR}/slinit-notify" "${ROOTFS_DIR}/usr/bin/slinit-notify"
install -m 755 "${BUILD_DIR}/slinit-journalctl" "${ROOTFS_DIR}/usr/bin/slinit-journalctl"
install -m 755 "${BUILD_DIR}/slinit-journald" "${ROOTFS_DIR}/usr/bin/slinit-journald"
install -m 755 "${BUILD_DIR}/slinit-runit-convert" "${ROOTFS_DIR}/usr/bin/slinit-runit-convert"
install -m 755 "${BUILD_DIR}/slinit-openrc-convert" "${ROOTFS_DIR}/usr/bin/slinit-openrc-convert"
install -m 755 "${BUILD_DIR}/slinit-systemd-convert" "${ROOTFS_DIR}/usr/bin/slinit-systemd-convert"
install -m 755 "${BUILD_DIR}/test-bind-unspec" "${ROOTFS_DIR}/usr/bin/test-bind-unspec"
# journalctl symlink so systemd-muscle-memory scripts work unchanged.
ln -sf slinit-journalctl "${ROOTFS_DIR}/usr/bin/journalctl"
ln -sf slinit "${ROOTFS_DIR}/sbin/init"

mkdir -p "${ROOTFS_DIR}/run" "${ROOTFS_DIR}/dev" "${ROOTFS_DIR}/proc" "${ROOTFS_DIR}/sys"
mkdir -p "${ROOTFS_DIR}/etc/slinit.d"
mkdir -p "${ROOTFS_DIR}/test"

# Install the assertion library into the guest
install -m 755 "${SCRIPT_DIR}/lib/assert.sh" "${ROOTFS_DIR}/test/assert.sh"

# Install the guest-side test runner
install -m 755 "${SCRIPT_DIR}/lib/guest-runner.sh" "${ROOTFS_DIR}/test/guest-runner.sh"

# Create initramfs
echo "[5/5] Creating initramfs..."
cd "${ROOTFS_DIR}"
# -R 0:0 records root ownership in the archive. cpio cannot chown as an
# unprivileged user, but the owner it *writes into the archive* is just
# metadata, so the VM gets a rootfs that looks like a real one instead of
# one owned by whoever ran the build. Without it every file came up owned
# by the build uid, and slinit-runner refused to preload
# libslinit-mlock.so into a service with "not owned by root" — correctly,
# since a library it loads into a root service must not be replaceable by
# a normal user. That refusal killed every `mlockall =` service, and
# 125-mlockall still reported PASS because it sampled the PID while the
# process was still the runner (see the case).
find . | cpio -o -H newc -R 0:0 2>/dev/null | gzip > "${OUTPUT_DIR}/initramfs-base.cpio.gz"
cp "${KERNEL}" "${OUTPUT_DIR}/vmlinuz-virt"
rm -f "${OUTPUT_DIR}/vmlinuz-lts"
if fetch_pinned "${KERNEL_LTS_URL}" "${CACHE_DIR}/vmlinuz-lts" "${KERNEL_LTS_SHA256}"; then
    cp "${CACHE_DIR}/vmlinuz-lts" "${OUTPUT_DIR}/vmlinuz-lts"
else
    echo "  note: no lts kernel — 126-numa-mempolicy will skip" >&2
fi

echo "VM build complete."
