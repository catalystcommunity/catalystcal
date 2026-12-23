# Deploy catalystcal

This guide tells how to run catalystcal for real users: with Docker Compose or
with the Helm chart. It also tells how to set up LinkKeys sign-in, act-as
application keys, backups, and upgrades.

## Parts

| Part | Image | Port | State |
| --- | --- | --- | --- |
| API | `containers.catalystsquad.com/public/catalystcal/api:<version>` | 7080 (API), 7081 (ops) | SQLite file on `/data` |
| Web | `containers.catalystsquad.com/public/catalystcal/web:<version>` | 8080 | None |

The web container (Caddy) serves the SPA. It also sends `/api/*` and
`/ics/*`, and each `POST /auth/callback`, to the API
(`CATALYSTCAL_API_UPSTREAM`, default `api:7080`).

### Public paths

| Path | Goes to | Note |
| --- | --- | --- |
| `/api/*` | API | CSIL-RPC (`/api/csil/v1/rpc`), sign-in start, health |
| `/ics/*` | API | iCalendar feeds. Must be public: Apple, Google, and Outlook fetch them with no session. |
| everything else | Web | The SPA. `/auth/callback` must go here: a `GET` is the SPA, and the web container sends a `POST` to the API. |

Do not make the ops port (7081) public. It is for probes only.

### One writer

The API keeps all data in one SQLite file. SQLite allows one writing
process. Thus:

- Run exactly ONE API process for each database file.
- Do not put the database on a network file system (NFS, SMB). SQLite
  locks and WAL shared memory do not work there. Use a local disk or a
  block volume (ReadWriteOnce).
- An upgrade stops the old API before the new API starts. Expect a short
  API outage on each upgrade.
- The web tier has no state. You can run more than one web container.

## Settings

The API reads `CATALYSTCAL_*` environment variables.

| Variable | Secret | Use |
| --- | --- | --- |
| `CATALYSTCAL_ENV` | no | `dev`, `nonprod`, or `prod` |
| `CATALYSTCAL_API_PORT` | no | API port (7080) |
| `CATALYSTCAL_OPS_PORT` | no | Ops port (7081): `/healthz`, `/readyz` |
| `CATALYSTCAL_DB_PATH` | no | SQLite file. Use `/data/catalystcal.db` in a container. |
| `CATALYSTCAL_JWT_SECRET` | **yes** | Token signing key. 32 bytes or more in prod. |
| `CATALYSTCAL_PUBLIC_URL` | no | The URL that people open, for example `https://catalystcal.example.com` |
| `CATALYSTCAL_CALLBACK_URL` | no | The sign-in callback: `<public URL>/auth/callback` |
| `CATALYSTCAL_DEV_AUTH_ENABLED` | no | Dev sign-in page. Works only with `CATALYSTCAL_ENV` `dev` or `nonprod`. Keep `false` in prod. |
| `CATALYSTCAL_ALLOWED_DOMAINS` | no | Comma-separated LinkKeys domains that can sign in |
| `CATALYSTCAL_ALLOWED_USERS` | no | Comma-separated LinkKeys accounts that can sign in |
| `CATALYSTCAL_BEARER_TTL_SECONDS` | no | Bearer token lifetime |
| `CATALYSTCAL_SESSION_TTL_HOURS` | no | Browser session lifetime |
| `CATALYSTCAL_LINKKEYS_IDP_DOMAIN` | no | The default LinkKeys identity domain, for a sign-in with no login name |
| `CATALYSTCAL_LINKKEYS_IDP_URL` | no | The base URL of the default IDP. Other domains use DNS. |
| `CATALYSTCAL_LINKKEYS_RP_DOMAIN` | no | This instance's relying-party domain |
| `CATALYSTCAL_LINKKEYS_APPLICATION_ID` | no | Expected application ID in a verified sign-in assertion. If empty, use the ID in the act-as key file when available. |
| `CATALYSTCAL_LINKKEYS_PKI_API_KEY` | **yes** | RP API key |
| `CATALYSTCAL_LINKKEYS_TCP_ADDR` | no | RP CSIL-RPC/TCP `host:port`. Empty: DNS discovery. |
| `CATALYSTCAL_LINKKEYS_TCP_FINGERPRINTS` | no | Pinned fingerprints of the RP domain keys (the `fp=` values of its `_linkkeys` TXT record). Empty: DNS discovery. |
| `CATALYSTCAL_SUBSCRIPTION_REFRESH_MINUTES` | no | How often catalystcal fetches subscribed calendars |
| `CATALYSTCAL_TRASH_RETENTION_DAYS` | no | How long a deleted event stays restorable (1 to 365, default 30) |
| `CATALYSTCAL_SUBSCRIPTION_ALLOW_PRIVATE` | no | Let subscriptions fetch private network addresses. Keep `false` on a shared instance. |
| `CATALYSTCAL_ACT_AS_APP_KEYS_FILE` | file is **secret** | Path to the act-as application keys JSON file |
| `CATALYSTCAL_ACT_AS_MAX_PRESENTATION_AGE_SECONDS` | no | The oldest act-as presentation that catalystcal accepts |
| `CATALYSTCAL_ACT_AS_HOME_TCP_ADDR` | no | The LinkKeys TCP server of the home domain of catalystcal's application account. The API renews its key attestations there. Default: `CATALYSTCAL_LINKKEYS_TCP_ADDR`. |
| `CATALYSTCAL_ACT_AS_HOME_TCP_FINGERPRINTS` | no | The domain key fingerprints of that server. Set it with `CATALYSTCAL_ACT_AS_HOME_TCP_ADDR`. Default: `CATALYSTCAL_LINKKEYS_TCP_FINGERPRINTS`. |
| `CATALYSTCAL_ALLOWED_APPLICATIONS` | no | Comma-separated applications that can sign in as themselves: `<subject_user_id>@<domain>/<application_id>`. Needs the act-as keys file. |
| `CATALYSTCAL_APP_PRESENTATION_MAX_AGE_SECONDS` | no | The oldest application presentation that catalystcal accepts (1 to 900, default 300) |
| `CATALYSTCAL_APP_BEARER_TTL_SECONDS` | no | The life of an application bearer (1 to 3600, default 900) |

For a production instance, set at least:

- `CATALYSTCAL_ENV=prod`
- `CATALYSTCAL_DEV_AUTH_ENABLED=false`
- `CATALYSTCAL_JWT_SECRET` (make it with `openssl rand -base64 48`)
- `CATALYSTCAL_PUBLIC_URL` and `CATALYSTCAL_CALLBACK_URL`
- `CATALYSTCAL_ALLOWED_DOMAINS` or `CATALYSTCAL_ALLOWED_USERS`
- The `CATALYSTCAL_LINKKEYS_*` values for your IDP and RP

## Docker Compose

`docker-compose.yml` is for a local try-out. It turns on the dev sign-in
page and binds the ports to 127.0.0.1 only.

```sh
docker compose up --build
```

Open http://localhost:8080.

To use Compose for a small real instance:

1. Make a `.env` file next to `docker-compose.yml`. Set the production
   values from the list above. Compose reads `.env` automatically.
2. Put a TLS proxy in front of port 8080. The public URL must use HTTPS.
3. Start catalystcal: `docker compose up -d --build`.

The database is in the `catalystcal_data` volume. `docker compose down` keeps it.
`docker compose down -v` deletes it.

## Helm

The chart is in `helm_chart/`. `deploy/values-example.yaml` is a starting
point. It holds no secrets.

### Install

1. Make a namespace and the API Secret:

   ```sh
   kubectl create namespace catalystcal
   kubectl -n catalystcal create secret generic catalystcal-secrets \
     --from-literal=CATALYSTCAL_JWT_SECRET="$(openssl rand -base64 48)" \
     --from-literal=CATALYSTCAL_LINKKEYS_PKI_API_KEY="<RP API key>"
   ```

2. Copy `deploy/values-example.yaml`. Change the host names, the domains,
   and the Gateway or Ingress settings.
3. Install:

   ```sh
   helm upgrade --install catalystcal ./helm_chart -n catalystcal -f my-values.yaml
   ```

If you do not set `secrets.existingSecret`, the chart makes a Secret. It
makes a random `CATALYSTCAL_JWT_SECRET` on the first install and keeps it on each
upgrade. The RP API key then comes from `linkkeysRp.apiKey`.

### What the chart makes

- API Deployment: 1 replica, `strategy: Recreate`, a ReadWriteOnce
  PersistentVolumeClaim on `/data`, a read-only root file system, `/tmp`
  as an emptyDir, user 65532. Liveness is `/healthz` and readiness is
  `/readyz` on the ops port.
- The data PVC has `helm.sh/resource-policy: keep`. `helm uninstall` does
  not delete it.
- Web Deployment and an optional HorizontalPodAutoscaler
  (`autoscaling.web`). There is no API autoscaler, on purpose.
- Services for the API and the web tier.
- An HTTPRoute (`gateway.httpRoute`) or an Ingress (`ingress`). Both send
  `/api` and `/ics` to the API and `/` to the web tier.
- A ConfigMap with the non-secret `CATALYSTCAL_*` values (`config.*`).
- Options: a LinkKeys RP (`linkkeysRp.enabled`), the act-as keys mount
  (`actAs.enabled`), and a backup CronJob (`backup.enabled`).

The chart refuses `config.devAuthEnabled: true` unless `config.env` is `dev`
or `nonprod`.

### Check the install

```sh
kubectl -n catalystcal get pods
kubectl -n catalystcal port-forward deploy/catalystcal-api 7081:7081
curl http://localhost:7081/readyz
curl https://catalystcal.example.com/api/health
```

## LinkKeys sign-in

catalystcal is a LinkKeys relying party (RP). People sign in at their LinkKeys
identity provider (IDP). The API needs an RP to verify each sign-in.

A person types a login name, for example `tod@todandlorna.com`, on the sign-in
page. The API finds the LinkKeys server of that domain from the `https=` value
of the `_linkkeys_apis.<domain>` TXT record (else `https://<domain>`) and
sends the browser there. The callback URL carries `?domain=<domain>`, and the
API accepts only an assertion that the keys of that domain signed. Each domain
that people sign in from must be in `CATALYSTCAL_ALLOWED_DOMAINS` (or have a
person in `CATALYSTCAL_ALLOWED_USERS`), unless both lists are empty.

The sign-in page has a "Remember my login name" box. It keeps the name in the
browser `localStorage` only.

Set these values (Helm `config.linkkeys.*`):

- IDP domain and IDP URL: the default LinkKeys instance. The API uses it for a
  sign-in with no login name, and uses the IDP URL in place of DNS for that
  domain. Both are optional.
- RP domain: the domain of the RP that signs the sign-in requests.
  LinkKeys binds each assertion to this audience. When the RP is an
  existing LinkKeys instance (the usual setup), this is the domain of that
  instance. Leave it empty to use the IDP domain.
- The callback URL: `<public URL>/auth/callback`. It must use `https`.
  LinkKeys refuses an `http` callback (`callback_not_https`). The callback
  host does not have to be in the RP domain. The user's IDP must run
  LinkKeys 0.17.0 or later for a callback host outside the RP domain.
- Set `config.linkkeys.applicationId` if catalystcal must check for a
  specific application ID. By default it checks the ID in the act-as key
  file when that file is configured.

### Consent for each application

Use LinkKeys 0.17.0 or later for the RP and IDP. The RP gets the application ID
from the account that owns the API key. Give the account a display name
that users recognize on the consent screen, such as "CatalystCal".

When you upgrade LinkKeys, it converts each active account with an API key
and no password to an application account. Its username becomes its
application ID. Check that this ID matches the expected sign-in ID and the
ID in the act-as key file, if configured. LinkKeys removes act-as grants
in the old encoding. Users must grant that access again.

### Claims

catalystcal sends its own claim request with each sign-in. It does not use the
`RP_CLAIMS_CONFIG` of the RP. The request is in
`api/internal/linkkeys/tcp.go` (`CatalystCalClaims`):

| Claim | Kind | Why |
| --- | --- | --- |
| `handle` | required | Shares and delegations find people by handle. |
| `display_name` | optional | The name that catalystcal shows. |
| `email` | optional | Kept for invitations. |

`handle` is required because LinkKeys asks for consent again only when a
required claim is missing from an earlier grant. LinkKeys approves a new
optional claim silently and does not release it. When a person has no
handle, the consent screen asks for one. A person who declines the handle
cannot sign in.

### Post-quantum LinkKeys

catalystcal needs LinkKeys 0.17.0 or later on the RP and on each
IDP. Earlier LinkKeys servers do not work:

- The API proves the RP server with an ML-DSA-65 domain key over the TLS
  channel (`Handshake/bind`). An earlier server does not have this operation.
- Signed requests and sealed tokens are too large for URLs. The API sends
  the browser to the IDP with a form `POST`, and the IDP sends the browser
  back with a form `POST` to the callback URL.

To upgrade an instance:

1. Upgrade the LinkKeys server first.
2. If you set `linkkeysRp.tcpFingerprints`, put the old and the new `fp=`
   values in it (the LinkKeys transition record). Remove the old values
   after LinkKeys activates the new keys. With DNS discovery, do nothing:
   the API reads DNS again when the server proves a key that it does not know.
   Do the same for `actAs.homeTcpFingerprints`. The act-as connection
   does not use DNS discovery.
3. Upgrade catalystcal.
4. If you use act-as, replace the application keys. See
   [Replace Ed25519 application keys](#replace-ed25519-application-keys).

`CATALYSTCAL_LINKKEYS_TCP_ALLOW_INSECURE` was removed. If it is `true`, the
API does not start.

Then select how the API reaches an RP.

### Use an existing LinkKeys instance

This is the usual setup.

Make an API key on that instance. The key needs only the `api_access`
relation:

```sh
linkkeys user create catalystcal-api "CatalystCal" --application-id catalystcal --relation api_access
```

Put the key in the API Secret as `CATALYSTCAL_LINKKEYS_PKI_API_KEY`.

The API talks to the RP with CSIL-RPC over TCP and TLS. Leave
`linkkeysRp.tcpAddr` and `linkkeysRp.tcpFingerprints` empty to discover
them from DNS (`_linkkeys_apis.<domain>` and `_linkkeys.<domain>` TXT
records), or set them. In the same cluster, use the Service address of the
instance. `deploy/values-example.yaml` shows the settings.

### Run an RP in the cluster

Set `linkkeysRp.enabled: true`. The chart runs a LinkKeys container in RP
mode with its own Service. The API uses
`catalystcal-linkkeys-rp:4987` (for the release name `catalystcal`). After the
first deploy:

1. Open a shell in the RP pod.
2. Run `linkkeys domain init` to make the domain keys.
3. Run `linkkeys user create catalystcal-api "CatalystCal" --application-id catalystcal`. Save the key
   in `linkkeysRp.apiKey` (or in your existing Secret).
4. Run `linkkeys domain dns-check`. Publish the TXT record that it shows.
5. Put the fingerprints from that record in `linkkeysRp.tcpFingerprints`.
6. Run `helm upgrade` again.

The in-cluster RP has the same shape as the one in the longhouse chart.

## Act-as application keys

A LinkKeys act-as grant lets another application act as a catalystcal user. For
this, catalystcal needs its own LinkKeys application identity and ML-DSA-65 signing
keys. The API reads them from a JSON file (`CATALYSTCAL_ACT_AS_APP_KEYS_FILE`).
The file contains private key seeds. Treat it as a secret.

Without the file, the API works, but act-as grants do not.

1. Make the key file and enroll it at the LinkKeys server of your domain.
   Use the application ID of the RP account for the key file. The API key
   of the application account authorizes enrollment. Read the key from a file; do not type it in a command.

   ```sh
   catalystcal app-keys generate --file ./act-as-app-keys.json \
     --domain example.com --user-id <account UUID> --instance-id catalystcal-prod-1
   catalystcal app-keys enroll --file ./act-as-app-keys.json \
     --tcp-addr linkkeys.example.com:4987 --fingerprints <fp>[,<fp>] \
     --api-key-file ./account-api-key
   ```

   `generate` writes three ML-DSA-65 signing keys (mode 0600). It does not
   replace a file. The TCP address and the fingerprints are in the
   `_linkkeys_apis` and `_linkkeys` TXT records of the domain.
2. Make a Secret from the file:

   ```sh
   kubectl -n catalystcal create secret generic catalystcal-act-as \
     --from-file=app-keys.json=./act-as-app-keys.json
   ```

3. Set the values:

   ```yaml
   actAs:
     enabled: true
     existingSecret: catalystcal-act-as
     secretKey: app-keys.json
   ```

The chart mounts the file read-only at
`/run/secrets/catalystcal/act-as/app-keys.json` and sets
`CATALYSTCAL_ACT_AS_APP_KEYS_FILE`. `actAs.appKeysJson` can hold the JSON inline,
but then the key seeds are in your values file. Do not use it in
production.

With Docker Compose, mount the file read-only and set
`CATALYSTCAL_ACT_AS_APP_KEYS_FILE` (see the comments in `docker-compose.yml`).

An attestation of an application key lives 24 hours (the LinkKeys
default). The API renews the attestations at start and every 6 hours, at
the RP server, or at `actAs.homeTcpAddr` when the home domain of the
account is a different LinkKeys server. The renewal is signed by each key;
it sends no API key. If the renewal fails for a day, consent screens and
application sign-in stop working. Look for "act-as key attestation
renewal failed" in the API log. `catalystcal app-keys renew` renews by
hand.

### Replace Ed25519 application keys

A key file from before the post-quantum change has Ed25519 keys (no
`algorithm` field). LinkKeys refuses Ed25519 signatures from 2027-01-21.
Replace the keys before that date. After it, you must enroll a new instance.
The API logs a warning at start while the file has Ed25519 keys.

1. Get the key file from your secret store. Keep a copy.
2. Replace the keys. The command changes the file and revokes the Ed25519
   keys at the home domain:

   ```sh
   catalystcal app-keys migrate --file ./act-as-app-keys.json \
     --tcp-addr linkkeys.example.com:4987 --fingerprints <fp>[,<fp>]
   ```

   After an error, run the command again with the same file. The file has
   the seeds of the new keys. Do not go back to the copy.
3. Put the new file in the Secret at once, and restart the API. Until then,
   the API signs with revoked keys, and act-as consent does not work.

## Application principals

An application can call catalystcal as itself, with no user. Longhouse uses
this to keep one calendar for each house. The application signs an
application presentation with its LinkKeys application key. catalystcal
checks the key through its RP and gives a short bearer.

The application presentation is a catalystcal type, not a LinkKeys type
(`csil/catalystcal.csil`, `ApplicationPresentation`). The Go client signs
it for you (`clients/go`, `AppSigner` and `AppSession`).

To accept an application:

1. Set up the act-as application keys (the section above). The key file
   names catalystcal's own application identity. A presentation must name
   that identity as its audience.
2. Get the full identity of the application: the LinkKeys account id, its
   domain, and the application id. The application id alone is not
   sufficient: anyone can enroll an application with any id.
3. Add it to the values:

   ```yaml
   actAs:
     enabled: true
     existingSecret: catalystcal-act-as
     allowedApplications: "01a1...@longhouse.example.com/longhouse"
   ```

What catalystcal checks, in this order:

1. The presentation decodes.
2. The audience is catalystcal's own identity (from the key file, never from
   the request).
3. The request digest is SHA-256 of
   `catalystcal/AuthService/exchange-application-presentation`.
4. `presented_at` is not older than the maximum age and not in the future,
   with 60 seconds of clock skew.
5. The signer is in `CATALYSTCAL_ALLOWED_APPLICATIONS`. This check comes
   before the key lookup, so an anonymous caller cannot make the RP fetch
   the keys of any instance.
6. The RP resolves the signer instance. A stale RP answer is refused with
   503: it is not current proof of the key.
7. The key is a usable signing key: ML-DSA-65, or Ed25519 until 2027-01-21.
8. The signature verifies over CBOR([`catalystcal-application-presentation-v1`, presentation]).
9. The nonce was not used before. catalystcal keeps it for the maximum age
   plus two times the skew.

An application bearer is a self bearer for the application principal. The
dispatcher checks the allow list at each call. To stop an application,
remove it from the list and restart the API. A revoked application key
stops at the next exchange, at most `CATALYSTCAL_APP_BEARER_TTL_SECONDS`
later.

## Backups

All catalystcal data is in one SQLite database. In WAL mode, recent changes are in
`catalystcal.db-wal` until SQLite moves them into `catalystcal.db`. A plain file copy of
`catalystcal.db` while the API runs can be incomplete or damaged. Use the SQLite online backup API
(`sqlite3 .backup`). It makes a consistent copy while the API writes.

### Helm backup CronJob

Set `backup.enabled: true`. On each run (`backup.schedule`, default 03:17
UTC each day), the job:

1. Runs `sqlite3 /data/catalystcal.db ".backup ..."` against the live database.
2. Runs `PRAGMA integrity_check` on the copy. The job fails if the check
   fails.
3. Writes `catalystcal-<UTC time>.db` to its own PVC (`backup.persistence`).
4. Deletes the oldest copies, and keeps `backup.keep` (default 14).

The job must run on the node of the API pod. SQLite WAL readers share
memory with the writer through the `-shm` file, and the data volume is
ReadWriteOnce. The chart adds a required pod affinity for this. If the API
pod is not running, the job cannot start.

The backup PVC is in the same cluster as the database. Copy the backups to
another place too, for example with a job that uploads the newest file to
object storage. To copy one file by hand, start a temporary pod that mounts
the backup PVC (`catalystcal-backup` for the release name `catalystcal`), then use `kubectl cp` from that pod.
The API image has no shell, so `kubectl cp` from the API pod does not work.

### Manual backup

With the `sqlite3` CLI on a host that can open the file (the same host as
the API):

```sh
sqlite3 /path/to/catalystcal.db ".backup '/path/to/catalystcal-backup.db'"
sqlite3 /path/to/catalystcal-backup.db "PRAGMA integrity_check;"
```

With Docker Compose:

```sh
docker run --rm -v catalystcal_catalystcal_data:/data -v "$PWD":/backup keinos/sqlite3:3.53.4 \
  sqlite3 /data/catalystcal.db ".backup '/backup/catalystcal-backup.db'"
```

The volume name has the Compose project name as a prefix. Run
`docker volume ls` to find it.

### Restore

1. Stop the API. Helm: `kubectl -n catalystcal scale deploy/catalystcal-api --replicas=0`.
   Compose: `docker compose stop api`.
2. Mount the data volume in a temporary pod or container.
3. Remove `catalystcal.db-wal` and `catalystcal.db-shm`.
4. Copy the backup file to `/data/catalystcal.db`. Make sure user 65532 owns it.
5. Start the API. Helm: `helm upgrade` (it sets 1 replica again), or
   `kubectl -n catalystcal scale deploy/catalystcal-api --replicas=1`. Compose:
   `docker compose start api`.

Test a restore before you need one.

## Upgrades

1. Read the release notes.
2. Make a backup (see above).
3. Upgrade:

   ```sh
   helm upgrade catalystcal ./helm_chart -n catalystcal -f my-values.yaml \
     --set image.api.tag=<version> --set image.web.tag=<version>
   ```

   Without the `--set` values, the images use the chart `appVersion`.

4. Watch the API pod: `kubectl -n catalystcal rollout status deploy/catalystcal-api`.

The API Deployment uses `Recreate`. The old pod stops before the new pod
starts, so two API processes never write the same file. The API is down
for a short time during each upgrade. The web tier rolls normally.

Database migrations are embedded in the API binary. Set
`api.migrateInitContainer: true` to run `catalystcal migrate` in an init container
before `catalystcal serve` starts. If a migration fails, the new pod does not start.
Restore the backup and deploy the old version to go back. Do not run an old
API against a database that a newer version changed.

With Docker Compose:

```sh
git pull
docker compose up -d --build
```

## Release images

CI builds and pushes the images on each release tag:

- `containers.catalystsquad.com/public/catalystcal/api:<version>` and `:latest`
- `containers.catalystsquad.com/public/catalystcal/web:<version>` and `:latest`

The packaged Helm chart is attached to the GitHub release. Use a version
tag in production, not `latest`.
