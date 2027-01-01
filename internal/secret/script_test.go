// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import (
	"strings"
	"testing"
)

func TestSanitizeScriptKeepsReferences(t *testing.T) {
	for _, script := range []string{
		`DB_PASSWORD=$(cat /run/secrets/x) && exec app`,
		`DB_PASSWORD="$(cat /run/secrets/x)" exec app`,
		`DB_PASSWORD=$(cat "$DB_PASSWORD_FILE"); app`,
		`DB_PASSWORD="$(cat "${DB_PASSWORD_FILE}")" app`,
		`DB_PASSWORD=$(< /run/secrets/x) app`,
		`export PGPASSWORD="$pw" && psql`,
		`PGPASSWORD=${PW} psql`,
		`psql "host=db password=$PW"`,
		`psql "host=db password=$PW user=app"`,
		`printf '[client]\npassword=%s\n' "$pw" > /tmp/my.cnf`,
		`printf "password=%s" "$pw"`,
		`printf 'password="%s"\n' "$pw"`,
		`sh -c 'DB_PASSWORD="$(cat /run/secrets/x)" app'`,
		`redis-cli -a "$(cat /run/secrets/redis)" ping`,
		`redis-cli -a $REDIS_PASSWORD ping`,
		`mysqladmin ping -uroot -p"$(cat /run/secrets/root)" --silent`,
		`redis-server --requirepass "$REDIS_PASSWORD" --save 60 1`,
		`pg_isready --no-password -h db`,
	} {
		if got := SanitizeScript(script); got != script {
			t.Errorf("SanitizeScript(%q) = %q; want it unchanged", script, got)
		}
	}
}

func TestSanitizeScriptRedactsWholeValues(t *testing.T) {
	for script, want := range map[string]string{
		`PASSWORD=hunter2 app`:                              `PASSWORD=[REDACTED] app`,
		`PASSWORD='a b' app`:                                `PASSWORD=[REDACTED] app`,
		`PASSWORD='$ecret' app`:                             `PASSWORD=[REDACTED] app`,
		`PASSWORD=$PW"hunter2" app`:                         `PASSWORD=[REDACTED] app`,
		`PASSWORD="$PW"hunter2 app`:                         `PASSWORD=[REDACTED] app`,
		`PASSWORD="$PW"'hunter2' app`:                       `PASSWORD=[REDACTED] app`,
		`PASSWORD=$PW\ hunter2 app`:                         `PASSWORD=[REDACTED] app`,
		`PASSWORD=$PW$(echo hunter2) app`:                   `PASSWORD=[REDACTED] app`,
		`PASSWORD=$(echo hunter2) app`:                      `PASSWORD=[REDACTED] app`,
		`PASSWORD=$(cat /x; echo hunter2) app`:              `PASSWORD=[REDACTED] app`,
		`PASSWORD=$(echo "a)b hunter2") app`:                `PASSWORD=[REDACTED] app`,
		"PASSWORD=`echo hunter2` app":                       `PASSWORD=[REDACTED] app`,
		`PASSWORD=${PW:-hunter2} app`:                       `PASSWORD=[REDACTED] app`,
		`PASSWORD=${PW:-hunter 2} app`:                      `PASSWORD=[REDACTED] app`,
		`PASSWORD=$(cat /run/secrets/Zk39sLq0vBn47TyUe2Xw)`: `PASSWORD=[REDACTED]`,
		`PASSWORD=%shunter2 app`:                            `PASSWORD=[REDACTED] app`,
		`PASSWORD=$(echo hunter2`:                           `PASSWORD=[REDACTED]`,
		`PASSWORD="hunter2 app`:                             `PASSWORD=[REDACTED]`,
		`psql "host=db password=hunter2 user=app"`:          `psql "host=db password=[REDACTED] user=app"`,
		`psql "password=$PW"hunter2 -l`:                     `psql "password=[REDACTED]" -l`,
		`psql "password=a;hunter2"`:                         `psql "password=[REDACTED]"`,
		`sh -c 'echo "password=hunter2" "x" > f'`:           `sh -c 'echo "password=[REDACTED]" "x" > f'`,
		`redis-cli -a 'hunter 2' ping`:                      `redis-cli -a [REDACTED] ping`,
		`mysql -uroot -phunter2 -e 'SELECT 1'`:              `mysql -uroot -p[REDACTED] -e 'SELECT 1'`,
		`app --password $PW'hunter2' -v`:                    `app --password [REDACTED] -v`,
		`curl http://app:hunter2@db/`:                       `curl http://app:[REDACTED]@db/`,
	} {
		got := SanitizeScript(script)
		if got != want {
			t.Errorf("SanitizeScript(%q) = %q; want %q", script, got, want)
		}
		if again := SanitizeScript(got); again != got {
			t.Errorf("a second pass changes %q to %q", got, again)
		}
	}
}

// FuzzSanitizeScript: what SanitizeText hides in a script stays hidden.
func FuzzSanitizeScript(f *testing.F) {
	const value = "hun!ter2"
	for _, seed := range []string{`PASSWORD=hun!ter2`, `a "password=$PW"hun!ter2`, `sh -c 'x "password=hun!ter2" y'`, `redis-cli -a "hun!ter2"`, `mysql -phun!ter2`, `app --token $(hun!ter2)`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, script string) {
		if strings.ContainsAny(script, "%)<>") {
			return // these end a value for a shell or printf, not for SanitizeText
		}
		if strings.Count(script, value) == 1 && !strings.Contains(SanitizeText(script), value) && strings.Contains(SanitizeScript(script), value) {
			t.Errorf("SanitizeScript(%q) = %q", script, SanitizeScript(script))
		}
	})
}
