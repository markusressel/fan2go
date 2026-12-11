# Running fan2go

After successfully verifying your configuration you can launch fan2go from the CLI and make sure the initial setup is
working as expected. Assuming you put your configuration file in `/etc/fan2go/fan2go.yaml` run:

```shell
sudo fan2go
```

Alternatively you can specify the path to your configuration file like this:

```shell
sudo fan2go -c /home/markus/my_fan2go_config.yaml
```

Stop it with Ctrl+C. fan2go hands every fan back as configured by `controlMode.onExit` (see
[Advanced options](../configuration/fans.md#advanced-options)).

## Reloading the configuration

fan2go reloads its configuration when the content of the config file changes, or when it receives `SIGHUP`
(e.g. `sudo systemctl kill -s HUP fan2go`):

- The new config is validated first. If it is invalid, the error is logged and sent as a notification, and fan2go
  keeps running with the current config without touching the fans.
- A valid config replaces all fan controllers: each fan is handed back for a few seconds and then controlled with
  the new config.
- While a fan is being analyzed for the first time, the reload waits until the analysis has finished, so the
  analysis isn't started over.
- `dbPath` and `profiling` only take effect after a restart; a reload that changes them logs a warning.
- If the config file can't be watched (e.g. because the inotify limits are reached, or the config directory was
  replaced), fan2go warns once and keeps running; `SIGHUP` still works.

## Systemd

When installing fan2go using a package, it comes with a [systemd unit file](https://github.com/markusressel/fan2go/blob/master/fan2go.service). To enable it simply run:

```shell
sudo systemctl daemon-reload
sudo systemctl enable --now fan2go
# follow logs
journalctl -u fan2go -f
```

!!! note

    To use a config path other than the default, override `ExecStart` in a drop-in
    (`sudo systemctl edit fan2go`) instead of editing the unit file, which is replaced on the next package upgrade:

    ```ini
    [Service]
    # an empty ExecStart= removes the one of the unit
    ExecStart=
    ExecStart=/usr/bin/fan2go -c /path/to/fan2go.yaml --no-style
    ```

The unit restarts fan2go 10 seconds after it exited, unless it exited because of a config error (exit code 78, see
[Exit codes](../reference/cli.md#exit-codes)). After fixing the config, start it again with `sudo systemctl restart fan2go`.

The unit restricts what fan2go can access. Two restrictions can affect your config:

- **Network:** only connections from and to localhost are allowed (`IPAddressDeny=any`, `IPAddressAllow=localhost`).
  Setting `statistics.host` or `api.host` to `0.0.0.0` is not enough to reach them from another machine; packets from
  other addresses are dropped silently.
- **Filesystem:** the system is read-only for fan2go (`ProtectSystem=strict`), except for `/sys/class/hwmon`,
  `/sys/class/thermal`, `/sys/devices` and the unit's directories `/var/lib/fan2go`, `/etc/fan2go`,
  `/var/log/fan2go` and `/run/fan2go`. A `dbPath` outside these directories can't be written, so fan2go doesn't
  start: it needs to write its lock file (`<dbPath>.lock`) and the database. It exits with a config error (exit
  code 78) that names the directory. Keep the database in `/var/lib/fan2go` (the default): `/run/fan2go` is emptied
  at every boot.

To lift one of them, add a drop-in with `sudo systemctl edit fan2go`, for example:

```ini
[Unit]
# a custom dbPath on another file system: start fan2go after it is mounted
RequiresMountsFor=/srv/fan2go

[Service]
# allow remote Prometheus scrapes and API clients from the local network
# (statistics.host / api.host must be set to 0.0.0.0 or that interface's address, too)
IPAddressAllow=192.168.1.0/24
# make a custom dbPath writable
ReadWritePaths=/srv/fan2go
```

A directory in `ReadWritePaths=` must exist: create it first (e.g. `sudo mkdir -p /srv/fan2go`). Otherwise systemd
can't set up the sandbox, and the start fails with `status=226/NAMESPACE` before fan2go runs, every 10 seconds.

Then restart fan2go with `sudo systemctl restart fan2go`.
