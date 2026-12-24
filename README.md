# bootc-vdi

Virtual desktops from one bootc image, that keep themselves up to date.

- [KubeVirt](https://kubevirt.io) runs the desktops.
- [Flight Control](https://github.com/flightctl/flightctl) gives them their image
  and updates them.
- [Corral](https://github.com/tuna-os/corral) knows who uses which desktop, and
  shows its screen.

This project connects the three: desktops join Flight Control by themselves, and
an update waits while a person uses the desktop.

**Status:** early. The plugin works in the test cluster below. There is no
release yet, so you build it yourself.

## Use it

You need KubeVirt with snapshots, Flight Control 1.4 with Kubernetes sign-in in
the same cluster, and Corral. The image needs Flight Control's agent, in the
version of your service, and cloud-init. `scripts/kind.sh` has such an image.
If your registry needs a sign-in or has its own CA, the image needs those too:
each desktop pulls its updates itself.

1. Build the plugin, and the image for the controller:

   ```sh
   go build -o ~/.local/share/corral/plugins/ ./cmd/corral-bootc-vdi
   podman build -t registry.example.com/bootc-vdi:dev . && podman push registry.example.com/bootc-vdi:dev
   ```

2. Install the controller. Read both files first: they have its rights. Change
   the image in `controller.yaml`, and `corral-vms` if your pools are in another
   namespace.

   ```sh
   kubectl apply -f deploy/controller.yaml -f deploy/flightctl-role.yaml
   kubectl -n flightctl get secret flightctl-ca-bundle -o jsonpath='{.data.ca-bundle\.crt}' | base64 -d > ca.crt
   kubectl -n bootc-vdi create configmap flightctl-ca --from-file=ca.crt
   ```

3. Make a fleet in Flight Control with your image. Its selector must have both
   labels. The second one is how updates wait for people:

   ```yaml
   selector:
     matchLabels:
       corral.dev/pool: office
       corral.dev/updates: "on"
   ```

4. Make the pool, and let it join:

   ```sh
   corral vdi pool create office --image registry.example.com/desktop:stable --size 25
   flightctl certificate request --expiration 365d > agent.yaml
   corral bootc-vdi join office --fleet office --agent-config agent.yaml
   rm agent.yaml
   ```

The controller starts each free desktop, lets it in, gives it the fleet's version
and stops it. After that you only change the fleet.

| Command | What it does |
|---|---|
| `corral bootc-vdi status` | Each desktop, its image and what it waits for |
| `corral bootc-vdi update-now DESKTOP` | Updates a desktop although a person has it. It restarts |

Neither needs an account in Flight Control. The controller writes what it did to
the ConfigMap `bootc-vdi-status` in its own namespace, and they read that.

Corral shows the same: the widget **Desktop updates** and the page **Desktop
images** come from this plugin. A person whose desktop has an update waiting sees
**Update** beside it. That button needs a Corral with
[updates that wait for people](https://github.com/tuna-os/corral/blob/main/docs/vdi.md),
which is not released yet; `update-now` does the same without it.

What happens to a desktop:

- **Nobody has it:** the controller reserves it, updates it and gives it back. Two
  of a pool at a time (`--parallel`). Nobody can get it in that time.
- **A person has it:** it stays as it is, and updates after the person leaves.
- **The update fails:** Flight Control's agent goes back to the old version. That
  desktop stays reserved, no other desktop of the pool starts that version, and
  the next change of the fleet repairs it.

## Try it on one machine

```sh
scripts/kind.sh up      # cluster, KubeVirt, Flight Control, a registry
scripts/kind.sh image   # a bootc desktop image with the agent
scripts/kind.sh pool    # Corral makes a pool from the image, and it joins
scripts/kind.sh test    # people come and go while the image changes
scripts/kind.sh down
```

You need Linux with KVM, about 12 GB of memory, 60 GB of disk, and docker,
kubectl, kind, helm, jq, git, go and podman. The script uses `sudo` for podman
and for one line in `/etc/hosts`. It is for tests only. The `kind` workflow runs
the same script.

## License

[Apache-2.0](LICENSE)
