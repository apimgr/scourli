pipeline {
    agent none

    triggers {
        // Devel build at 3am UTC (matches GitHub Actions devel.yml) and
        // devel devel image rebuild at 4am UTC (matches docker.yml build-devel job)
        cron('TZ=UTC\n0 3 * * *\n0 4 * * *\n0 6 1 1,4,7,10 *')
    }

    environment {
        PROJECT_NAME = 'scourli'
        PROJECT_ORG = 'apimgr'
        BINDIR = 'binaries'
        RELDIR = 'releases'
        INTERNAL_NAME = 'scourli'

        // =========================================================================
        // GIT PROVIDER CONFIGURATION
        // Uncomment ONE block below based on your git hosting platform
        // =========================================================================

        // ----- GITHUB (default) -----
        GIT_FQDN = 'github.com'
        GIT_CREDENTIALS_ID = 'github-token'
        REGISTRY = "ghcr.io/${PROJECT_ORG}/${INTERNAL_NAME}"
        DOCS_URL = "https://github.com/${PROJECT_ORG}/${INTERNAL_NAME}/tree/main/docs"

        // ----- GITEA / FORGEJO (self-hosted) -----
        // GIT_FQDN = 'git.example.com'  // Your Gitea/Forgejo domain
        // GIT_CREDENTIALS_ID = 'gitea-token'
        // REGISTRY = "${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}"

        // ----- GITLAB (gitlab.com or self-hosted) -----
        // GIT_FQDN = 'gitlab.com'  // or your self-hosted GitLab domain
        // GIT_CREDENTIALS_ID = 'gitlab-token'
        // REGISTRY = "registry.${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}"

        // ----- DOCKER HUB -----
        // GIT_FQDN = 'github.com'  // Git provider (separate from registry)
        // GIT_CREDENTIALS_ID = 'dockerhub-token'
        // REGISTRY = "docker.io/${PROJECT_ORG}/${INTERNAL_NAME}"

        // =========================================================================
    }

    stages {
        stage('Setup') {
            agent { label 'amd64' }
            steps {
                script {
                    def tempBase = sh(script: 'printf "%s" "${TMPDIR:-$HOME/.local/tmp}"', returnStdout: true).trim()
                    env.PROJECT_TMP_DIR = "${tempBase}/${env.PROJECT_ORG}/${env.INTERNAL_NAME}"
                    env.DISTRIBUTION_LICENSE = sh(
                        script: "sed -n 's/^distribution_license:[[:space:]]*//p' IDEA.md | head -n1 | tr -d '[:space:]'",
                        returnStdout: true
                    ).trim()
                    if (!env.DISTRIBUTION_LICENSE) {
                        env.DISTRIBUTION_LICENSE = 'GPL-3.0-or-later'
                    }
                    if (!(env.DISTRIBUTION_LICENSE ==~ /^[A-Za-z0-9.+-]+$/)) {
                        error('Invalid distribution_license in IDEA.md')
                    }
                    env.GO_CACHE = "${env.PROJECT_TMP_DIR}/go/mod"
                    env.GO_BUILD = "${env.PROJECT_TMP_DIR}/go/build"
                    // Determine build type and version
                    if (env.TAG_NAME && env.TAG_NAME ==~ /^(\d{14}|[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*))-beta$/) {
                        // Beta identity follows the pushed timestamp or SemVer beta tag.
                        env.BUILD_TYPE = 'beta'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.TAG_NAME && env.TAG_NAME ==~ /^[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/) {
                        // Release build (tag push) - matches release.yml
                        env.BUILD_TYPE = 'release'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.TAG_NAME) {
                        error("Unsupported release tag '${env.TAG_NAME}'")
                    } else if (env.BRANCH_NAME == 'main') {
                        // Devel build - matches devel.yml
                        // Devel identity is the commit being built, not a timestamp
                        env.BUILD_TYPE = 'devel'
                        env.VERSION = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    } else {
                        // Other branches - dev build
                        env.BUILD_TYPE = 'dev'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-dev'
                    }
                    if (env.TAG_NAME) {
                        def tagCommit = sh(
                            script: 'git rev-parse --verify "refs/tags/${TAG_NAME}^{commit}"',
                            returnStdout: true
                        ).trim()
                        def checkedOutCommit = sh(script: 'git rev-parse HEAD', returnStdout: true).trim()
                        if (tagCommit != checkedOutCommit) {
                            error("Release tag '${env.TAG_NAME}' does not point at the checked-out commit")
                        }
                    }
                    env.COMMIT_ID = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    env.BUILD_EPOCH = sh(script: 'date -u +%s', returnStdout: true).trim()
                    env.BUILD_DATE = sh(script: "date -u -d @${env.BUILD_EPOCH} +\"%Y-%m-%dT%H:%M:%SZ\"", returnStdout: true).trim()
                    def timerBuild = currentBuild.getBuildCauses().any { cause ->
                        cause._class == 'hudson.triggers.TimerTrigger$TimerTriggerCause'
                    }
                    env.JENKINS_TIMER_BUILD = timerBuild.toString()
                    env.JENKINS_TIMER_HOUR_UTC = timerBuild
                        ? new Date(currentBuild.startTimeInMillis).format('HH', TimeZone.getTimeZone('UTC'))
                        : ''
                    def fullHistoryScanCause = currentBuild.getBuildCauses().any { cause ->
                        cause._class == 'hudson.triggers.TimerTrigger$TimerTriggerCause' ||
                            cause._class == 'hudson.model.Cause$UserIdCause'
                    }
                    def hasPreviousCommit = sh(script: 'git rev-parse --verify HEAD~1^{commit} >/dev/null 2>&1', returnStatus: true) == 0
                    env.SECRET_SCAN_FULL_HISTORY = (fullHistoryScanCause || !hasPreviousCommit).toString()
                    // OFFICIAL_SITE (optional): site.txt wins; otherwise use Jenkins credentials or leave empty
                    // Never guess or assume - must be explicitly defined by user
                    env.OFFICIAL_SITE = sh(script: '[ -f site.txt ] && cat site.txt || echo "${OFFICIAL_SITE:-}"', returnStdout: true).trim()
                    env.SERVER_LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                    env.CLI_LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                    env.HAS_CLI = sh(script: '[ -d src/client ] && echo true || echo false', returnStdout: true).trim()
                }
                sh 'mkdir -p ${BINDIR} ${RELDIR} ${PROJECT_TMP_DIR}/runs ${GO_CACHE} ${GO_BUILD}'
                echo "Build type: ${BUILD_TYPE}, Version: ${VERSION}"
            }
        }

        stage('Generate API artifacts') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -w /app \
                        -e CGO_ENABLED=0 \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest sh -c ' \
                            set -e; \
                            bash scripts/check-generated.sh'
                '''
            }
        }

        stage('Build Server') {
            parallel {
                // Linux
                stage('Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-amd64 ./src
                        '''
                    }
                }
                stage('Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-arm64 ./src
                        '''
                    }
                }
                // Darwin (macOS)
                stage('Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-amd64 ./src
                        '''
                    }
                }
                stage('Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-arm64 ./src
                        '''
                    }
                }
                // Windows
                stage('Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-amd64.exe ./src
                        '''
                    }
                }
                stage('Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-arm64.exe ./src
                        '''
                    }
                }
                // FreeBSD
                stage('FreeBSD AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-amd64 ./src
                        '''
                    }
                }
                stage('FreeBSD ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${SERVER_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-arm64 ./src
                        '''
                    }
                }
            }
        }

        // CLI builds - only if src/client/ exists (matches GitHub Actions)
        stage('Build CLI') {
            when {
                expression { env.HAS_CLI == 'true' }
            }
            parallel {
                stage('CLI Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-amd64 ./src/client
                        '''
                    }
                }
                stage('CLI Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-arm64 ./src/client
                        '''
                    }
                }
                stage('CLI Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-amd64 ./src/client
                        '''
                    }
                }
                stage('CLI Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-arm64 ./src/client
                        '''
                    }
                }
                stage('CLI Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-amd64.exe ./src/client
                        '''
                    }
                }
                stage('CLI Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-arm64.exe ./src/client
                        '''
                    }
                }
                stage('CLI FreeBSD AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-amd64 ./src/client
                        '''
                    }
                }
                stage('CLI FreeBSD ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-arm64 ./src/client
                        '''
                    }
                }
            }
        }

        // The GUI has separate artifacts because goffi loads platform graphics libraries at runtime.
        // Keep it out of the static CLI and omit BSD, where the windowing layer is unavailable.
        stage('Build GUI client') {
            when {
                expression { env.HAS_CLI == 'true' && fileExists('src/client/gui') }
            }
            parallel {
                stage('GUI Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-linux-amd64 ./src/client
                        '''
                    }
                }
                stage('GUI Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-linux-arm64 ./src/client
                        '''
                    }
                }
                stage('GUI Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-darwin-amd64 ./src/client
                        '''
                    }
                }
                stage('GUI Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-darwin-arm64 ./src/client
                        '''
                    }
                }
                stage('GUI Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-windows-amd64.exe ./src/client
                        '''
                    }
                }
                stage('GUI Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${CLI_LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-gui-windows-arm64.exe ./src/client
                        '''
                    }
                }
            }
        }

        stage('Test') {
            agent { label 'amd64' }
            steps {
                sh '''
                    mkdir -p "${PROJECT_TMP_DIR}/runs"
                    COVDIR=$(mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX")
                    trap 'rm -r -- "$COVDIR"' EXIT
                    docker run --rm --user 0:0 \
                        --name "${PROJECT_NAME}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \\n')" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v "$COVDIR":/cov \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'mkdir -p /cov/data && go test -v -cover ./... -args -test.gocoverdir=/cov/data && go tool covdata textfmt -i=/cov/data -o=/cov/coverage.out && PCT=$(go tool cover -func=/cov/coverage.out | awk "/^total:/ {gsub(\"%\",\"\",\$3); print int(\$3)}") && THRESHOLD=$(awk -f scripts/coverage-minimum.awk IDEA.md) && echo "Coverage: ${PCT}% (threshold: ${THRESHOLD}%)" && [ "$PCT" -ge "$THRESHOLD" ]'
                '''
            }
        }

        stage('Database compatibility') {
            when {
                expression {
                    env.JENKINS_TIMER_BUILD != 'true' || env.JENKINS_TIMER_HOUR_UTC == '06'
                }
            }
            agent { label 'amd64' }
            steps {
                sh 'sh tests/database_compatibility.sh'
            }
        }

        // Security - matches the ci.yml security jobs (secret scan, workflow policy, vulnerability scan, image scan)
        stage('Security') {
            parallel {
                stage('Secret scan') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            if [ "${SECRET_SCAN_FULL_HISTORY}" = "true" ]; then
                                docker run --rm -v ${WORKSPACE}:/repo -w /repo trufflesecurity/trufflehog:latest@sha256:9c7a8325d43a4af2960d3f21d61a08981d8a1bf0542e007efa2e47097e386452 \
                                    git file://. --results=verified --exclude-paths=.github/trufflehog-exclude.txt --fail
                            else
                                docker run --rm -v ${WORKSPACE}:/repo -w /repo trufflesecurity/trufflehog:latest@sha256:9c7a8325d43a4af2960d3f21d61a08981d8a1bf0542e007efa2e47097e386452 \
                                    git file://. --since-commit HEAD~1 --results=verified,unknown --exclude-paths=.github/trufflehog-exclude.txt --fail
                            fi
                        '''
                    }
                }
                stage('Workflow policy') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            bad=$(grep -RnE '^[[:space:]]*uses:' .github/ .gitea/ .forgejo/ 2>/dev/null | grep -vE '@[0-9a-f]{40}([[:space:]]|$)' || true)
                            if [ -n "$bad" ]; then echo "unpinned actions found:"; echo "$bad"; exit 1; fi
                        '''
                    }
                }
                stage('Vulnerability scan') {
                    when { expression { fileExists('go.sum') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                casjaysdev/go:latest \
                                govulncheck ./...
                        '''
                    }
                }
                stage('License check') {
                    when { expression { fileExists('go.mod') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck --user 0:0 \
                                --name "${PROJECT_NAME}-$(head -c4 /dev/urandom | od -An -tx1 | tr -d '[:space:]')" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                                -w /app \
                                casjaysdev/go:latest \
                                bash scripts/verify-licenses.sh
                        '''
                    }
                }
                stage('Image scan') {
                    when { expression { fileExists('docker/Dockerfile') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker build -t local/scan-target:ci -f docker/Dockerfile .
                            bash tests/docker-image-check.sh local/scan-target:ci
                            docker run --rm -v /var/run/docker.sock:/var/run/docker.sock ghcr.io/aquasecurity/trivy:0.76.1@sha256:790fd66d1697395d8693d1acaa1ea702406a20f109b6fc7bac8db623eca6c06c \
                                image --exit-code 1 --severity CRITICAL,HIGH local/scan-target:ci
                        '''
                    }
                    post {
                        always {
                            sh 'docker rmi local/scan-target:ci || true'
                        }
                    }
                }
            }
        }

        // Stable Release - matches release.yml (tag push only)
        stage('Release: Stable') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'release' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='.forgejo' --exclude='binaries' --exclude='releases' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                archiveArtifacts artifacts: 'releases/*', fingerprint: true
            }
        }

        // Beta Release - matches beta.yml (*-beta tag only)
        stage('Release: Beta') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'beta' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='.forgejo' --exclude='binaries' --exclude='releases' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                archiveArtifacts artifacts: 'releases/*', fingerprint: true
            }
        }

        // Devel Release - matches devel.yml (main + scheduled)
        stage('Release: Devel') {
            agent { label 'amd64' }
            when {
                expression {
                    env.BUILD_TYPE == 'devel' &&
                        (env.JENKINS_TIMER_BUILD != 'true' || env.JENKINS_TIMER_HOUR_UTC == '03')
                }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='.forgejo' --exclude='binaries' --exclude='releases' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e PROJECT_TMP_DIR=${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e TMPDIR=${PROJECT_TMP_DIR}/runs \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                archiveArtifacts artifacts: 'releases/*', fingerprint: true
            }
        }

        // Docker - matches docker.yml (ALL branches and tags)
        stage('Docker') {
            agent { label 'amd64' }
            when {
                anyOf {
                    branch 'main'
                    buildingTag()
                }
            }
            steps {
                script {
                    def tags = "-t ${REGISTRY}:${COMMIT_ID}"

                    if (env.BUILD_TYPE == 'release') {
                        // Release tag - version, latest, YYMM
                        def yymm = new Date().format('yyMM')
                        tags += " -t ${REGISTRY}:${VERSION}"
                        tags += " -t ${REGISTRY}:latest"
                        tags += " -t ${REGISTRY}:${yymm}"
                    } else if (env.BUILD_TYPE == 'beta') {
                        // Beta branch - beta
                        tags += " -t ${REGISTRY}:beta"
                    }
                    // else: all other branches get only the {commit_id} tag
                    // above — :devel is built separately by the "Docker: Devel"
                    // stage below, never by this stage

                    // Login to container registry
                    // Works with: ghcr.io, registry.gitlab.com, gitea/forgejo, docker.io
                    withCredentials([string(credentialsId: env.GIT_CREDENTIALS_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            printf '%s' "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    // Build multi-arch with OCI labels and manifest annotations
                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --label "maintainer=casjay <casjay@yahoo.com>" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - Privacy-respecting self-hosted metasearch engine" \
                            --label "org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}" \
                            --label "org.opencontainers.image.version=${VERSION}" \
                            --label "org.opencontainers.image.schema-version=${VERSION}" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --annotation "manifest:maintainer=casjay <casjay@yahoo.com>" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - Privacy-respecting self-hosted metasearch engine" \
                            --annotation "manifest:org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            ${tags} \
                            --push \
                            .
                        docker pull ${REGISTRY}:${COMMIT_ID}
                        bash tests/docker-image-check.sh ${REGISTRY}:${COMMIT_ID}
                    """
                }
            }
        }

        // Docker Devel - matches docker.yml build-devel job (main push + daily cron, never the main Docker stage)
        stage('Docker: Devel') {
            agent { label 'amd64' }
            when {
                allOf {
                    branch 'main'
                    expression {
                        env.JENKINS_TIMER_BUILD != 'true' || env.JENKINS_TIMER_HOUR_UTC == '04'
                    }
                }
            }
            steps {
                script {
                    // Runs on every push to main and on the 4am UTC timer. The
                    // 3am timer runs the rolling platform-binary release only.
                    // This builds one static :devel tag; MODE=development is
                    // baked into Dockerfile.dev via ENV.
                    withCredentials([string(credentialsId: env.GIT_CREDENTIALS_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            printf '%s' "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile.dev \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --label "maintainer=casjay <casjay@yahoo.com>" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - Privacy-respecting self-hosted metasearch engine" \
                            --label "org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}" \
                            --label "org.opencontainers.image.version=${VERSION}" \
                            --label "org.opencontainers.image.schema-version=${VERSION}" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --annotation "manifest:maintainer=casjay <casjay@yahoo.com>" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - Privacy-respecting self-hosted metasearch engine" \
                            --annotation "manifest:org.opencontainers.image.licenses=${DISTRIBUTION_LICENSE}" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            -t ${REGISTRY}:devel \
                            --push \
                            .
                        docker pull ${REGISTRY}:devel
                        bash tests/docker-image-check.sh ${REGISTRY}:devel
                    """
                }
            }
        }

    }

    post {
        always {
            cleanWs()
        }
    }
}
