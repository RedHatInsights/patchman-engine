#!/usr/bin/env bash

set -e

settings_dir=$(mktemp -d /tmp/patchman-sonar.XXXXXX)

# Download and add CA certificate if provided
if [[ -n "$SONAR_CERT_URL" ]]; then
    curl -fsSL "$SONAR_CERT_URL" -o "$settings_dir/ca.crt"
    cp "$JAVA_HOME/lib/security/cacerts" "$settings_dir/cacerts"
    "$JAVA_HOME/bin/keytool" -importcert -noprompt -alias patchman-sonar-ca \
        -file "$settings_dir/ca.crt" -keystore "$settings_dir/cacerts" -storepass changeit
    export SONAR_SCANNER_OPTS="${SONAR_SCANNER_OPTS:+$SONAR_SCANNER_OPTS }-Djavax.net.ssl.trustStore=$settings_dir/cacerts -Djavax.net.ssl.trustStorePassword=changeit"
fi

# Create SonarQube config file using env variables
cat > "$settings_dir/sonar-scanner.properties" <<EOF
sonar.projectKey=$PROJECT_KEY
sonar.projectName=$PROJECT_NAME
sonar.host.url=$SONAR_HOST_URL
sonar.login=$SONAR_LOGIN
EOF

exec sonar-scanner "-Dscanner.settings=$settings_dir/sonar-scanner.properties" "$@"
