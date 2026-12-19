#!/bin/sh
# 493 (4.23.0): the drop-ins of a unit's other names. alias493.service is a
# link to real493.service; alias493.service.d/ has an override. It applied to
# neither name, without a word; now the service has it and its own drop-in,
# whichever name starts it.
ran() {
    n=0
    while [ ! -s /run/test-493 ] && [ "$n" -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
    cat /run/test-493 2>/dev/null
}
ln -s real493.service /etc/systemd/system/alias493.service
for name in real493 alias493; do
    rm -f /run/test-493
    assert_exit_code "timeout 20 slinitctl --system start $name" 0 "$name starts"
    assert_eq "$(ran)" "alias alias own" "$name has the drop-ins of both names"
    assert_exit_code "timeout 20 slinitctl --system stop $name" 0 "$name stops"
done
test_summary
