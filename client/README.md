# The computer on the desk

A bootc image for a PC that only shows desktops. It starts, a person signs in to
Corral, and their desktop fills the screen. Flight Control can keep it up to date, as
it does with the desktops.

It is new. It has run in a VM only, and not yet on a real PC. There is no ready image:
build your own.

## Build it

```sh
podman build -t registry.example.com/desk-client:1 client
podman push registry.example.com/desk-client:1
```

It is CentOS Stream 10 with GNOME's kiosk session and Chromium from EPEL. Put it on a
PC with [bootc](https://bootc-dev.github.io/bootc/), for example with an installer from
[bootc-image-builder](https://github.com/osbuild/bootc-image-builder).

## Settings

One file, `/etc/corral-client.conf`:

```sh
SERVER=https://desktops.example.com/desk
IDLE=30
```

- `SERVER` is the address of `corral web`. Its page `/desk` has the person's desktops
  and nothing else; it needs a Corral after v0.10.0. With v0.10.0, use
  `https://desktops.example.com/#sel=desktops`. Without `SERVER`, the screen says that
  the computer does not know its server.
- The address has to begin with `https:`. With `http:`, others on the network could read
  the sign-in and see the desktop, so the screen says that instead. For a test, the line
  `INSECURE=yes` allows it.
- `IDLE` is after how many minutes without a key or the mouse the person is signed out.
  `0` is never. Without the line it is 30. **A film counts as nobody there.** The
  desktop itself goes on as the [broker](https://github.com/tuna-os/corral/blob/main/docs/vdi.md#sessions-and-reclaim)
  says, and the person gets it back when they sign in again.

The browser begins anew when the file changes, so a fleet can bring it:

```yaml
spec:
  template:
    spec:
      os: {image: "registry.example.com/desk-client:1"}
      config:
        - name: server
          inline:
            - path: /etc/corral-client.conf
              content: |
                SERVER=https://desktops.example.com/desk
      updatePolicy:
        updateSchedule: {at: "0 3 * * *", timeZone: "Europe/Berlin", startGraceDuration: "2h"}
```

**Give the fleet hours, as here.** A new image restarts the PC, also under a person who
works on it. With `updateSchedule`, it does so between 3 and 5 at night only. A PC that
is off at that time stays as it is, so leave them on, or let the firmware wake them.
The hours count for a new address too.

**Try each new image on one PC first**, with a fleet of its own. If an image does not
start, the PC does not go back by itself; somebody has to choose the last version in its
boot menu.

Install the PC from the name that the fleet has. With another name it restarts once
when it joins, although the image is the same.

For the first start, put the file and the agent's `/etc/flightctl/config.yaml` into an
image of your own:

```dockerfile
FROM registry.example.com/desk-client:1
COPY corral-client.conf /etc/corral-client.conf
COPY agent.yaml /etc/flightctl/config.yaml
```

Has your server a certificate of your own CA? Add the CA to that image. Then the browser
trusts it, and a registry with such a certificate works for the updates:

```dockerfile
COPY ca.pem /etc/pki/ca-trust/source/anchors/site.pem
RUN update-ca-trust
```

`agent.yaml` has a credential, so keep that image private. An admin approves each PC in
Flight Control, because nothing here can check which PC it is.

## What stays of a person

Nothing on the disk: the home folder and the browser's files are in memory. The browser
begins anew, without cookies, when

- nobody used it for `IDLE` minutes,
- somebody presses Alt+F4,
- or the settings change.

If the sign-in page belongs to another service, that service can still know the person
in its own way, for example by a certificate. There are no downloads, no saved
passwords, no file dialogs and no developer tools.

**It is no lock.** Links on the pages can lead to other sites, and somebody who can open
the PC or start it from a USB stick can change it. Use a password for the firmware.

## Why a browser

Corral's [GNOME app](https://github.com/tuna-os/corral/tree/main/desktop/gnome) connects
with a token of the server, which is not a person, and the broker gives such a token no
desktop. In a browser, each person signs in with whatever stands before `corral web`,
also with a second factor.

## Try it

`test.sh IMAGE` boots the image in a VM and looks at its screen. `closed-test.sh IMAGE`
does so without internet, with a server that has a certificate of its own CA. `fleet-test.sh IMAGE`
lets it join a Flight Control in kind and updates it with a fleet. The `client`
workflow runs them all.
