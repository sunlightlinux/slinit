#!/bin/sh
# Test: slinitctl enable and disable follow Also= of a unit (4.25.0).
#
# Only the service named was enabled; what its [Install] says goes with it
# was not.

U=/etc/systemd/system
mkdir -p $U /etc/slinit.d/boot.d
unit() { # name, [Install] lines
    printf "[Service]\nExecStart=/bin/sleep 1000\n[Install]\n$2" > "$U/test-672$1.service"
}
unit '' 'WantedBy=multi-user.target\nAlso=test-672part.service test-672wait.service test-672gone.service\n'
unit part 'WantedBy=multi-user.target\nAlso=test-672.service test-672deep.service\n'
unit deep 'RequiredBy=test-672part.service\n'
unit wait 'WantedBy=network-online.target\n'

out=$(timeout 30 slinitctl --system enable test-672 2>&1); rc=$?
echo "$out"
assert_eq "$rc" 0 "the enable succeeds"
for s in test-672 test-672part test-672deep; do
    assert_service_state $s STARTED "$s is up"
    assert_eq "$(slinitctl --system is-enabled $s 2>&1)" enabled "$s is enabled"
done
assert_eq "$(slinitctl --system is-enabled test-672wait 2>&1)" disabled "a unit of network-online.target alone is not"
assert_contains "$out" "test-672wait.service goes with test-672.service" "and that is told"
assert_contains "$out" "test-672gone.service goes with test-672.service" "as is a missing one"

timeout 30 slinitctl --system disable test-672 2>&1
assert_eq "$?" 0 "the disable succeeds"
for s in test-672 test-672part test-672deep; do
    wait_for_service $s STOPPED 10
    assert_eq "$(slinitctl --system is-enabled $s 2>&1)" disabled "$s is disabled"
done

rm -f $U/test-672*.service
test_summary
