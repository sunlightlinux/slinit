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
                sh 'env --default-signal=HUP go test -race -count=1 -timeout 10m ./...'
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
