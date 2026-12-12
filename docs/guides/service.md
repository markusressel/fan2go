# Running fan2go

This page is for you if fan2go works in the foreground (see [First steps](../getting-started/first-steps.md)) and you
want it to start at boot, or if something fails under the systemd unit: a custom `dbPath`, Prometheus scrapes from
another machine, a start that fails with `status=226/NAMESPACE`, or a config change that doesn't seem to apply.

## Running it by hand

```shell
sudo fan2go
```

Without `-c`, fan2go uses the first `fan2go.yaml` it finds in this order (`.yml` and `.json` work too):

1. the current directory (`./fan2go.yaml`)
2. the home directory of the user that runs fan2go (`$HOME/fan2go.yaml`; with `sudo`, usually `/root`)
3. `/etc/fan2go/fan2go.yaml`

So a `fan2go.yaml` in the directory you start fan2go from wins over the one in `/etc/fan2go`. The log names the file it
uses (`Using configuration file at: ...`). To use another file, give its path:

```shell
sudo fan2go -c /etc/fan2go/custom.yaml
```

Stop it with Ctrl+C. fan2go hands every fan back as configured by `controlMode.onExit` (see
[Advanced options](../configuration/fans.md#advanced-options)).

## Systemd

The packages come with a [systemd unit file](https://github.com/markusressel/fan2go/blob/master/fan2go.service). If
you installed the binary or compiled fan2go yourself, install the unit first: copy `fan2go.service` from the tag of
your release to `/etc/systemd/system/`, then run `sudo systemctl daemon-reload` so systemd sees it. The unit expects
the binary at `/usr/bin/fan2go`. See [Installing fan2go](../getting-started/install.md#install-the-systemd-unit).

Enable it, so fan2go starts now and at every boot:

```shell
sudo systemctl enable --now fan2go
# follow logs
journalctl -u fan2go -f
```

The unit starts fan2go with `-c /etc/fan2go/fan2go.yaml`, so the search order above doesn't apply to it.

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

The unit restricts what fan2go can access:

- **Network:** only connections from and to localhost are allowed (`IPAddressDeny=any`, `IPAddressAllow=localhost`).
  Setting `statistics.host` or `api.host` to `0.0.0.0` is not enough to reach them from another machine; packets from
  other addresses are dropped silently.
- **Filesystem:** the system is read-only for fan2go (`ProtectSystem=strict`). It can write only to
  `/sys/class/hwmon`, `/sys/class/thermal`, `/sys/devices`, the unit's directories `/var/lib/fan2go`, `/etc/fan2go`,
  `/var/log/fan2go` and `/run/fan2go`, and its own private `/tmp` and `/var/tmp` (`PrivateTmp=true`), which no other
  program sees and which are emptied when fan2go stops. `/home`, `/root` and `/run/user` are hidden
  (`ProtectHome=true`).
- **Devices:** fan2go can open only the devices the unit allows (`DeviceAllow=`): hwmon, thermal, I2C and NVIDIA
  GPUs, disks read-only, and a few others.
- **External commands:** the commands of `cmd` fans and sensors run in the same sandbox. See
  [Running under systemd](external-commands.md#running-under-systemd) for what that breaks.

A `dbPath` outside the writable directories can't be written, so fan2go doesn't start: it needs to write its lock
file (`<dbPath>.lock`) and the database. It exits with a config error (exit code 78) that names the directory. Keep
the database in `/var/lib/fan2go` (the default): `/run/fan2go` is deleted every time fan2go stops.

To lift a restriction, add a drop-in with `sudo systemctl edit fan2go`, for example:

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

## Reloading the configuration

fan2go reloads its configuration when the content of the config file changes, or when it receives `SIGHUP`
(e.g. `sudo systemctl kill -s HUP fan2go`), without a restart. On a reload:

- The new config is validated first. If it is invalid, the error is logged and sent as a notification, and fan2go
  keeps running with the current config without touching the fans.
- A valid config replaces all fan controllers: each fan is handed back for a few seconds and then controlled with
  the new config.
- While a fan is being analyzed for the first time, the reload waits until the analysis has finished, so the
  analysis isn't started over.
- `dbPath` and `profiling` only take effect after a restart; a reload that changes them logs a warning.
- If the config file can't be watched (e.g. because the inotify limits are reached, or the config directory was
  replaced), fan2go warns once and keeps running; `SIGHUP` still works.
