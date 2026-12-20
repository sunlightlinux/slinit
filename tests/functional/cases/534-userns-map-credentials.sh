#!/bin/sh
# 534-userns-map-credentials — a namespace-user service is the user its ID
# map gives it, and a service with a mount namespace sees its own
# credentials only.
#
# On the host's side: who owns a file the service makes, and who owns what
# slinit made for it. The uid the service sees would not tell: inside, an
# unmapped owner and the host's root look alike.

if [ ! -e /proc/self/ns/user ]; then
    echo "SKIP: no user namespaces in this kernel"
    exit 77
fi

W=/tmp/test-534
mkdir -p $W/out
chmod 755 $W
chmod 1777 $W/out
echo open > $W/secret
chmod 600 $W/secret

cat > $W/probe.sh <<'EOF'
# probe.sh NAME: who the service is, what it may read, and which
# credentials it finds; then it stays.
W=/tmp/test-534
{
    echo "uid=$(id -u) secret=$(cat $W/secret 2>/dev/null || echo refused)" \
        "own=$(cat "$CREDENTIALS_DIRECTORY/key" 2>/dev/null || echo none)" \
        "other=$(cat /run/credentials/test-534-other/key 2>/dev/null || echo none)"
} > $W/out/$1.tmp
mv $W/out/$1.tmp $W/out/$1
exec sleep 600
EOF

svc() { # name, then the lines of the service
    { echo "type = process"; echo "command = /bin/sh $W/probe.sh $1"; cat; } > /etc/slinit.d/test-534-$1
    slinitctl --system start test-534-$1 > $W/$1.start 2>&1
    _n=0
    while [ ! -e $W/out/$1 ] && [ $_n -lt 30 ]; do sleep 1; _n=$((_n + 1)); done
    _line=$(cat $W/out/$1 2>/dev/null)
    echo "INFO: $1: [$_line] $(cat $W/$1.start)"
}

# Root's, and left running: its credentials are there for the others.
svc other <<EOF
set-credential = key:theirs
EOF
assert_contains "$_line" "uid=0 secret=open own=theirs" "a plain root service has its credential and root's power"

svc plain <<EOF
set-credential = key:mine
EOF
assert_contains "$_line" "own=mine other=theirs" "without a mount namespace root sees every credential"

svc sandbox <<EOF
set-credential = key:mine
protect-system = full
EOF
assert_contains "$_line" "own=mine other=none" "with one it sees its own alone"

# Through a link, as /var/run is one on most systems (here it may be a
# directory, so the case makes its own).
ln -s /run /run/t534.alias
mkdir -p $W/mnt
svc named <<EOF
set-credential = key:mine
bind-read-only-paths = /run/t534.alias/credentials/test-534-other:$W/mnt
EOF
assert_contains "$_line" "own=mine other=theirs" "one that binds another's directory, through a link, starts and sees it"
rm -f /run/t534.alias

svc mapped <<EOF
set-credential = key:mine
namespace-user = yes
namespace-uid-map = 0:100000:65536
namespace-gid-map = 0:100000:65536
EOF
assert_contains "$_line" "uid=0 secret=refused own=mine" "a mapped root has its credential and not the host root's file"
assert_eq "$(stat -c %u:%g $W/out/mapped)" "100000:100000" "on the host it is the user of the map"

svc user <<EOF
set-credential = key:mine
run-as = 8:8
namespace-user = yes
namespace-uid-map = 0:100000:65536
namespace-gid-map = 0:100000:65536
protect-system = full
EOF
assert_contains "$_line" "uid=8 secret=refused own=mine other=none" "run-as and the sandbox work under the map"
assert_eq "$(stat -c %u:%g $W/out/user)" "100008:100008" "and it is the map's user on the host"
assert_eq "$(stat -c %u /run/credentials/test-534-user/key)" "100008" "who owns its credential too"

# A map that names no user the service could be.
cat > /etc/slinit.d/test-534-nobody <<EOF
type = process
command = /bin/sh $W/probe.sh nobody
namespace-user = yes
namespace-uid-map = 5:100000:10
EOF
slinitctl --system start test-534-nobody > $W/nobody.start 2>&1
assert_eq "$([ -e $W/out/nobody ] && echo ran || echo refused)" "refused" "a map without a user for it fails the start"

for _s in user mapped named sandbox plain other nobody; do
    slinitctl --system stop test-534-$_s > /dev/null 2>&1
    rm -f /etc/slinit.d/test-534-$_s
done
assert_eq "$(ls -d /run/credentials/test-534-* 2>/dev/null)" "" "no credential is left after the stops"
rm -rf $W

test_summary
