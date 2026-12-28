BEGIN {
    minimum = 60
}

/^## Project variables[[:space:]]*$/ {
    in_variables = 1
    next
}

in_variables && /^#+[[:space:]]/ {
    in_variables = 0
}

in_variables && /^[[:space:]]*coverage_minimum[[:space:]]*:/ {
    if (found) {
        fail("coverage_minimum is defined more than once")
    }
    value = $0
    sub(/^[[:space:]]*coverage_minimum[[:space:]]*:[[:space:]]*/, "", value)
    gsub(/[[:space:]]/, "", value)
    if (value !~ /^[0-9]+$/) {
        fail("coverage_minimum must be a whole number from 0 through 100")
    }
    value += 0
    if (value > 100) {
        fail("coverage_minimum cannot exceed 100")
    }
    if (value > minimum) {
        minimum = value
    }
    found = 1
}

END {
    if (!failed) {
        print minimum
    }
}

function fail(message) {
    printf "ERROR: %s\n", message > "/dev/stderr"
    failed = 1
    exit 2
}
