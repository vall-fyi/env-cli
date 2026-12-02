# vall-env

Command line client for [vAll Env](https://env.vall.fyi): one encrypted home for your environment variables.
Get variables into any process, CI job or container without `.env` files lying around.

One static binary, Go standard library only. Talks to Env's REST API v1 (`https://env.vall.fyi/api/v1`).

## Install

Download a binary from [Releases](https://github.com/vall-fyi/env-cli/releases) (linux, darwin, windows; amd64 and arm64)
and check it against `SHA256SUMS`:

```sh
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
curl -fsSLO "https://github.com/vall-fyi/env-cli/releases/latest/download/vall-env-$os-$arch"
curl -fsSL https://github.com/vall-fyi/env-cli/releases/latest/download/SHA256SUMS | grep " vall-env-$os-$arch\$" | sha256sum -c -
sudo install -m 755 "vall-env-$os-$arch" /usr/local/bin/vall-env
```

Or with Go 1.24+:

```sh
go install github.com/vall-fyi/env-cli@latest   # installs the binary as env-cli; rename or alias it to vall-env
```

## Sign in

Create a token at [env.vall.fyi/tokens](https://env.vall.fyi/tokens) (*Full access* for your own machine), then:

```sh
vall-env login            # paste the vk_live_… token; it's checked and saved to ~/.config/vall-env/config.json (0600)
vall-env whoami
```

Or set `VALL_ENV_TOKEN` in the environment (CI, containers).

## Usage

```sh
echo '{"project":"billing-api","env":"dev"}' > .vall-env.json   # per repo; found in this or any parent directory

vall-env projects                     # list projects
vall-env envs                         # environments of the project (protected ones marked)
vall-env ls                           # keys; config values shown, secret values never
vall-env get DATABASE_URL
vall-env set STRIPE_KEY=sk_test_123   # secret by default
vall-env set --config LOG_LEVEL=info  # plain config
vall-env set --generate 48 SESSION_SECRET   # the server picks a random value that is never shown
vall-env unset OLD_KEY
vall-env import .env                  # move your .env in, then delete it (--config to import as config)
vall-env export > .env.local          # dotenv output, round-trips through import
vall-env run -- npm run dev           # variables arrive as normal environment variables
vall-env -e prod run -- ./server      # another environment
```

Settings, highest priority first: flags (`-p/--project`, `-e/--env`, `--url`), environment variables (`VALL_ENV_URL`,
`VALL_ENV_TOKEN`, `VALL_ENV_PROJECT`, `VALL_ENV_ENV`), `.vall-env.json`, `~/.config/vall-env/config.json`. The
environment defaults to `dev`, the server to `https://env.vall.fyi`.

`run` passes the command's exit code through and forwards Ctrl-C / SIGTERM to it. Env's values override variables of
the same name already in your shell.

### In production

Give each app a *Service* token limited to its project and environment:

```yaml
environment:
  VALL_ENV_TOKEN: ${BILLING_ENV_TOKEN}
  VALL_ENV_PROJECT: billing-api
  VALL_ENV_ENV: prod
# Dockerfile: ENTRYPOINT ["vall-env", "run", "--"]
```

## Access rules

Env enforces these on the server; the CLI shows the API's error message as it comes:

- **Protected environments** (e.g. `prod`): only org owners/admins (and tokens they created) read secret values.
  Everyone with write access can still set values and see which keys exist.
- **Agent tokens** never read secret values. They can create projects and set or generate values.
- `generate` values are never returned, not even to the caller that created them.

## Development

```sh
go test ./...     # against an in-process fake of the Env API
```

Releases: push a `v*` tag; the release workflow builds all platforms and attaches the binaries and `SHA256SUMS`.

## License

MIT © 2026 [vAll](https://vall.fyi)
