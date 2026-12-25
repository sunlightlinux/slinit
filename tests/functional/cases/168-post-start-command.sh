#!/bin/sh
# Test: post-start-command async execution.
# Validates:
#   1. post-start-command fires shortly after the service reaches STARTED.
#   2. post-start-command is asynchronous — it does NOT block the
#      service from promoting to STARTED: one that has not ended yet
#      must not delay STARTED.
#
# Semantics under test (pkg/service/process.go runOneShotUp): after
# startProcess() succeeds, the hook is launched in a goroutine; the
# scheduler does not wait for it.

wait_for_service "poststart-svc" "STARTED" 10
assert_service_state "poststart-svc" "STARTED" "poststart-svc reaches STARTED"

# Give the async hook a moment to write its marker.
sleep 2

_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -f /tmp/168-marker ]; then
    echo "OK: post-start marker present"
else
    echo "FAIL: post-start marker /tmp/168-marker missing"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

# Slow-hook service: STARTED while its hook still waits for /tmp/168-go.
wait_for_service "poststart-slow-svc" "STARTED" 10
assert_service_state "poststart-slow-svc" "STARTED" "poststart-slow-svc reaches STARTED without waiting for hook"

_TESTS_RUN=$((_TESTS_RUN + 1))
if [ ! -f /tmp/168-slow-marker ]; then
    echo "OK: slow post-hook has not yet fired (STARTED promoted without waiting)"
else
    echo "FAIL: slow post-hook already ran — STARTED may have been blocked on it"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

touch /tmp/168-go
i=0
while [ ! -f /tmp/168-slow-marker ] && [ $i -lt 30 ]; do sleep 1; i=$((i + 1)); done
_TESTS_RUN=$((_TESTS_RUN + 1))
if [ -f /tmp/168-slow-marker ]; then
    echo "OK: slow post-hook eventually completed and wrote its marker"
else
    echo "FAIL: slow post-hook marker never appeared"
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
fi

test_summary
