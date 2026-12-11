# External commands

fan2go supports using external executables for use as both sensor input, as well as fan output (and rpm input). There
are some considerations you should take into account before using this feature though:

## Security

Since fan2go requires root permissions to interact with lm-sensors, executables run by fan2go are also executed as root.
To prevent some malicious actor from taking advantage of this fan2go will only allow the execution of files that only
allow the root user (UID 0) to modify the file.

## Side effects

Running external commands repeatedly through fan2go can have unintended side effects. F.ex., on a laptop using hybrid
graphics, running `nvidia-settings` can cause the dedicated GPU to wake up, resulting in substantial increase in power
consumption while on battery. Also, fan2go expects to be able to update sensor values with a minimal delay, so using a
long running script or some network call with a long timeout could also cause problems. Each command is killed and
treated as failed after its `timeout` (default: 2s). fan2go warns if the `timeout` of a sensor command is not shorter
than the [`sensorStaleTimeout`](../how-it-works.md#sensor-failures): the sensor value would become stale while the command is still
running. Each command runs in its own process group: on timeout, the whole
process group is killed, including processes the command started in the background. A command that starts a
long-running background process (e.g. a daemon) and exits in time is not killed. If the background process keeps the
command's output open, fan2go uses the output shortly after the command itself has exited and closes its end of it, so
the background process should redirect its output (e.g. to `/dev/null`). With great power comes great responsibility, always
remember that :)

## Running under systemd

The commands of `cmd` fans and sensors run inside the sandbox of the [systemd unit](service.md#systemd), so
a script that works in a shell may fail under the unit. These restrictions may affect them:

- `PrivateTmp=true` gives fan2go its own, empty `/tmp`, and `ProtectHome=true` hides `/home`, `/root` and
  `/run/user`. Scripts that need the X server (e.g. `nvidia-settings`, which needs `/tmp/.X11-unix` and an
  `.Xauthority` file) or files in a home directory may fail.
- Device access is limited to the devices the unit allows (`DeviceAllow=`). Tools that talk to USB or HID devices,
  e.g. `liquidctl`, need access to them (e.g. `DeviceAllow=char-hidraw rw` and `DeviceAllow=char-usb_device rw`).
  `ipmitool` on the local BMC (in-band, `/dev/ipmi0`) needs `DeviceAllow=char-ipmidev rw`.
- The network restriction of the unit (only localhost, see [Running fan2go](service.md#systemd)) applies to commands, too, e.g. to `ipmitool -I lanplus`.
- `NoNewPrivileges=true` and the limited capabilities (`CapabilityBoundingSet=`) keep commands from gaining
  privileges: `sudo`, `su` or `runuser` don't work in scripts.
- The system call filter (`SystemCallFilter=`) and `MemoryDenyWriteExecute=true` may break some tools, e.g. runtimes
  with a JIT compiler or code that uses libffi closures.
- The system is read-only except for the paths above, and `MemoryMax=256M` and `TasksMax=512` include the commands.

Lift what your commands need with the same kind of drop-in (`sudo systemctl edit fan2go`), not by editing the unit
file, which is replaced on the next package upgrade. For example:

```ini
[Service]
# scripts in /root or /home
ProtectHome=false
# liquidctl
DeviceAllow=char-hidraw rw
DeviceAllow=char-usb_device rw
# ipmitool on the local BMC
DeviceAllow=char-ipmidev rw
```

Then restart fan2go with `sudo systemctl restart fan2go`.
