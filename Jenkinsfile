// The unit tier on Sunlight itself, run by the Jenkins Organization Folder
// of sunlightlinux on every branch and pull request of this repository
// that carries this file.
//
// Why this exists next to .github/workflows/tests.yml: every job there
// runs on Ubuntu, and Sunlight is the system slinit is PID 1 of. This is
// the same vet, build and race-detector run on a Sunlight build machine,
// with the distribution's own Go, C library and kernel. The other tiers
// (functional, perf, fuzz, container) stay in tests.yml.
//
// The agent needs the `go` and `gcc` packages; the race detector needs
// cgo. A Go older than the toolchain line of go.mod fetches that
// toolchain by itself.

// Tells ntfy how a run ended. The topic is the secret, so the whole URL
// (https://ntfy.sh/<topic>) is the Jenkins credential "ntfy-url", a secret
// text. Without the credential, or when the message cannot be sent, the
// log says so and the result of the run stays what it was.
def ntfy(String what, String priority, String tags) {
    try {
        withCredentials([string(credentialsId: 'ntfy-url', variable: 'NTFY_URL')]) {
            withEnv(["NTFY_WHAT=${what}", "NTFY_PRIORITY=${priority}", "NTFY_TAGS=${tags}"]) {
                sh '''
                    curl -fsS -m 15 -o /dev/null \
                        -H "Title: $JOB_NAME #$BUILD_NUMBER $NTFY_WHAT" \
                        -H "Priority: $NTFY_PRIORITY" -H "Tags: $NTFY_TAGS" \
                        -H "Click: $BUILD_URL" \
                        -d "$BUILD_URL" "$NTFY_URL"
                '''
            }
        }
    } catch (err) {
        echo "ntfy: not sent (${err})"
    }
}

// What bounds the processes and threads of a run, for the log: the
// pids controller of the agent's cgroup and of every cgroup above it
// (pids.events counts the forks it refused), the kernel's own ceilings,
// and what the agent's user is running. The run on 8e7d15b6 had fork fail
// with EAGAIN in pkg/process under a process limit of 128043, and
// nothing in its log says what refused it. It never fails a run.
def limitsReport(String when) {
    withEnv(["REPORT_WHEN=${when}"]) {
        sh label: "limits ${when}", script: '''
            set +ex
            cg=$(sed -n "s/^0:://p" /proc/self/cgroup)
            echo "== limits $REPORT_WHEN: cgroup $cg"
            d=/sys/fs/cgroup$cg
            while :; do
                for f in pids.max pids.current pids.peak pids.events; do
                    if [ -r "$d/$f" ]; then echo "$d/$f:" $(cat "$d/$f"); fi
                done
                if [ "$d" = /sys/fs/cgroup ] || [ -z "$d" ]; then break; fi
                d=${d%/*}
            done
            echo "threads-max $(cat /proc/sys/kernel/threads-max), pid_max $(cat /proc/sys/kernel/pid_max)"
            echo "tasks of $(id -un): $(ps -L -u "$(id -u)" -o lwp= 2>/dev/null | wc -l), by command:"
            ps -L -u "$(id -u)" -o comm= 2>/dev/null | sort | uniq -c | sort -rn | head -n 15
            true
        '''
    }
}

pipeline {
    // Either build machine: the tests touch nothing of the slpkgs trees.
    agent { label 'sunlight || sunlight2' }

    options {
        timestamps()
        // The suite takes a few minutes. A lock-ordering mistake
        // deadlocks instead of failing, and must not hold a build
        // machine for long.
        timeout(time: 30, unit: 'MINUTES')
        disableConcurrentBuilds()
        buildDiscarder(logRotator(numToKeepStr: '50'))
    }

    stages {
        stage('Toolchain') {
            steps {
                sh 'go version && gcc --version | head -n 1 && uname -r'
                // What the tests inherit from the agent, for the log:
                // the processors, the limit on processes and threads of
                // the user, and the signals ignored and blocked.
                sh 'nproc && grep "^Max processes" /proc/self/limits && grep -E "^Sig(Ign|Blk)" /proc/self/status'
                script { limitsReport('before the tests') }
            }
        }

        stage('go vet') {
            steps {
                sh 'go vet ./...'
            }
        }

        stage('Build') {
            steps {
                sh 'go build ./...'
            }
        }

        stage('Unit tests with the race detector') {
            steps {
                // The same line as the unit job of tests.yml, behind
                // env: Jenkins runs a sh step under nohup, so SIGHUP
                // is ignored in it and in every child, and a shell
                // cannot trap a signal that was ignored when it
                // started. The fixtures that trap HUP then never see
                // one (0 hangups counted, a stop that waits for its
                // SIGKILL, a launcher test that hangs to the timeout).
                // A shell cannot put the signal back either; env can.
                //
                // Around it, the peak of the tasks on the whole system
                // (the last number of the fourth field of /proc/loadavg,
                // threads included), read every 0.1 s. A pid is taken
                // per thread and pid_max here is 32768: once they are
                // all taken, fork and thread creation fail with EAGAIN
                // whatever the user's limit is, which is what two runs
                // had in pkg/process. Whether the suite gets there is
                // what this measures. For the search only.
                sh '''
                    set +x
                    peak=$(mktemp)
                    echo 0 > "$peak"
                    (
                        max=0
                        while :; do
                            n=$(cut -d " " -f 4 /proc/loadavg)
                            n=${n#*/}
                            if [ "$n" -gt "$max" ]; then max=$n; echo "$max" > "$peak"; fi
                            sleep 0.1
                        done
                    ) &
                    sampler=$!
                    rc=0
                    echo "+ env --default-signal=HUP go test -race -count=1 -timeout 10m ./..."
                    env --default-signal=HUP go test -race -count=1 -timeout 10m ./... || rc=$?
                    kill "$sampler" 2>/dev/null
                    echo "== tasks on the system during the tests: peak $(cat "$peak"), pid_max $(cat /proc/sys/kernel/pid_max)"
                    rm -f "$peak"
                    exit "$rc"
                '''
            }
            post {
                always {
                    script { limitsReport('after the tests') }
                }
                // The two tests of pkg/process that failed on 8e7d15b6, by
                // themselves: whether they need the load of the whole
                // suite to fail. For the log only.
                failure {
                    sh 'env --default-signal=HUP go test -race -count=1 -v -run "TestMoreRlimitsReachTheService|TestRunningChildrenDoNotHoldThreads" ./pkg/process || true'
                }
            }
        }
    }

    // A message when a run fails, and one when the next good run follows it.
    post {
        failure {
            script { ntfy('failed', 'high', 'x') }
        }
        fixed {
            script { ntfy('is fixed', 'default', 'white_check_mark') }
        }
    }
}
