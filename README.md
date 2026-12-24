# bootc-vdi

Virtual desktops from one bootc image, that keep themselves up to date.

- [KubeVirt](https://kubevirt.io) runs the desktops.
- [Flight Control](https://github.com/flightctl/flightctl) gives them their image
  and updates them.
- [Corral](https://github.com/tuna-os/corral) knows who uses which desktop, and
  shows its screen.

This project connects the three: desktops join Flight Control by themselves, and
an update waits while a person uses the desktop.

**Status:** early. There is a [design](docs/design.md) and a test cluster that
shows that it works. The Corral plugin does not exist yet.

## Try it on one machine

```sh
scripts/kind.sh up      # cluster, KubeVirt, Flight Control, a registry
scripts/kind.sh image   # a bootc desktop image with the agent
scripts/kind.sh test    # two desktops join, then update
scripts/kind.sh down
```

You need Linux, about 12 GB of memory, and docker, kubectl, kind, helm, jq,
qemu-img and podman. The script uses `sudo` for podman and for one line
in `/etc/hosts`. It takes about 20 minutes. It is for tests only.

`test` checks that:

- two VMs from one disk that never ran join as two devices, and each request can
  be matched to its VM
- both take a new image from their fleet
- a desktop in use keeps its image and does not restart, and catches up later
- a refusing `beforeUpdating` hook ends an update for good, so it cannot be used
  to wait for a person

## License

[Apache-2.0](LICENSE)
