#!/bin/bash

set -e -o pipefail
MIGRATION_FILES=file://./database_admin/migrations

if (( $# > 0 )); then
    package_pattern='^(\.|\./[[:alnum:]_./-]+)$'
    test_pattern='^Test[[:alnum:]_]*$'
    if [[ $# -ne 2 || ! $1 =~ $package_pattern || $1 == *...* || ! $2 =~ $test_pattern ]]; then
        printf 'Usage: %s [./package TestName]\n' "$0" >&2
        exit 2
    fi
fi

go run ./scripts/feed_db.go inventory_hosts

# Create database
go run main.go migrate $MIGRATION_FILES

if (( $# == 0 )); then
    # Run database test, destroys and recreates database
    gotestsum --format=standard-verbose -- -v app/database_admin
fi

# Fill database with testing data
go run ./scripts/feed_db.go feed

if (( $# == 2 )); then
    ./dev/scripts/wait-for-kafka.sh
    curl -fsS --retry-all-errors --retry 60 --retry-delay 1 --retry-max-time 180 \
        --max-time 3 http://platform:9001/api/v3/dbchange >/dev/null
    exec ./scripts/go_test.sh "$1 -run ^$2\$ -count=1"
fi

# Normal test run - everything except database schema test
TEST_DIRS=$(go list -buildvcs=false ./... | grep -v "app/database_admin")
./scripts/go_test.sh "${TEST_DIRS}"
