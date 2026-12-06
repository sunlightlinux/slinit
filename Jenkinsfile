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
                // The same line as the unit job of tests.yml.
                sh 'go test -race -count=1 -timeout 10m ./...'
            }
        }
    }
}
