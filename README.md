# zkwatch

Monitor ZKTeco punch devices for downtime and timezone changes and get notified via telegram.

## Features

- **Periodic Terminal Polling**: Queries all paginated terminals (`/iclock/api/terminals/`) every `1m` (and immediately on startup or token refresh).
- **Availability & Timezone Monitoring**:
  - Detects down terminals (`state == "3"`).
  - Detects timezone mismatches against the expected `GMT+6` (`ExpectedTimezone = 6`).
- **Deduplicated Alerts & Recovery Notifications**: Sends `[WARNING]` alerts to the configured Telegram group when an issue starts and `[RECOVERED]` messages once the terminal comes back online or its timezone is restored.
- **Telegram Bot Commands**: Query live terminal stats, list down terminals, and fetch/refresh the ZKTeco API token directly from Telegram.
- **Role-Based Access Control**:
  - Group/authorized queries (`/help`, `/stats`, `/down`) work in the configured Telegram group or in private messages from `sudoers`.
  - Token management (`/token`, `/refresh`) is restricted to `sudoers` in private chat only, and persists the new token back to the config file.
- **Graceful Shutdown & Container Support**: Handles `SIGINT`/`SIGTERM` cleanly with a 10-second shutdown timeout, and ships with a multi-stage `Dockerfile` and hardened `docker-compose.yaml`.

## Prerequisites

- **Go** `1.27.5` or later (for local builds), **or** **Docker** & **Docker Compose**
- A ZKTeco server exposing `/api-token-auth/` and `/iclock/api/terminals/` with an admin user account
- A Telegram bot token from [@BotFather](https://t.me/BotFather), your Telegram user ID(s) for `sudoers`, and the target Telegram `group_id`

## Configuration

Copy `example.zkwatch.yaml` to `.zkwatch.yaml` and fill in your values:

```bash
cp example.zkwatch.yaml .zkwatch.yaml
```

By default, `zkwatch` looks for `.zkwatch.yaml` in the current working directory. You can specify a custom path with `--conf`:

```bash
./zkwatch --conf /path/to/config.yaml
```

## Running

### Local (Go / Make)

```bash
# Run directly
make run

# Or build the binary and run it
make build
./zkwatch --conf .zkwatch.yaml
```

### Docker Compose

Make sure `.zkwatch.yaml` exists in the project root (it is mounted into `/app/.zkwatch.yaml`), then start the container:

```bash
make up
```

Useful Docker targets:

```bash
make docker-build  # Build the Docker image
make logs          # Follow container logs
make down          # Stop and remove the container
```

## Telegram Bot Commands

| Command | Access | Description |
| --- | --- | --- |
| `/help` | Group or Sudoer (PM) | Show available commands, check interval, and expected timezone |
| `/stats` | Group or Sudoer (PM) | Show summary counts (Total, Online, Down, TZ Issues) and details for every terminal |
| `/down` | Group or Sudoer (PM) | List only terminals currently in `Down` state |
| `/token` | Sudoer (PM only) | Authenticate with ZKTeco, save the API token to config, and trigger an immediate check |
| `/refresh` | Sudoer (PM only) | Alias for `/token` |

Long responses from `/stats` and `/down` are automatically split into chunks to stay within Telegram's message length limit.

## Development

The `Makefile` provides standard targets for formatting, linting, and testing:

```bash
make test      # Run tests with race detector
make coverage  # Run tests and print coverage summary
make fmt       # Format Go source files
make vet       # Run go vet
make lint      # Run golangci-lint
make check     # Run fmt, vet, lint, and test
make tidy      # Tidy and verify go.mod/go.sum
make clean     # Remove build and coverage artifacts
```

## License

This project is licensed under the MIT License — see the [LICENSE](LICENSE) file for details.
