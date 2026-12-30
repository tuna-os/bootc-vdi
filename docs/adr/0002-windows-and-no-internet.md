# ADR-0002: Windows desktops, and sites without internet

**Status:** Proposed, 2026-12-30. Nothing here was tried with Windows: we have no Windows
image and no licence for one. **Tracks:** [#31](https://github.com/tuna-os/bootc-vdi/issues/31)

## Decision

1. **Windows desktops are pools of Corral, without this plugin.** Windows has no bootc and
   no agent of Flight Control, so there is nothing here that could update it in place. A new
   Windows image makes the desktops again, and Corral does that today.
2. **No `guestType` in a pool.** Corral makes a pool from any VM. What the plugin needs is a
   fleet, and a Windows pool has none.
3. **The image is a disk in a registry, and one template VM in the cluster.** Desktops are
   clones of the template. No desktop pulls the image.
4. **We publish no Windows image, and no part of one.** At most a recipe.
5. **For a site without internet, the list of what to bring is part of a release.** We write
   no mirror tool: `oras cp -r` copies an image with its signature. `skopeo copy` and
   `cosign copy` leave signatures like ours behind.

## Windows: what works and what is missing

| Step | How | State |
|---|---|---|
| Build | `corral windows create` installs from an ISO, with UEFI, TPM and virtio drivers. Then sysprep, and turn it off | Corral has the first part. Sysprep is by hand |
| Keep it | A `containerDisk` image: the disk in `/disk/` on an empty base, signed with cosign | By hand |
| Bring it in | `corral windows create win-2027-01 --import docker://IMAGE@sha256:…` puts it on a volume, once for each image | Exists, and gives the VM its TPM and its devices. For Linux: `corral create --kubevirt --import`. **Not tried with a real Windows disk** |
| A pool | `corral vdi pool create win --from win-2027-01 --ephemeral --size 5` | Exists |
| A new image | `corral vdi pool update win --from win-2027-02 --try 10m` | Exists. The guest agent must answer, else nobody gets it |
| Go back | The same command with `--from win-2027-01` | Exists |
| Clean up | Delete old templates | By hand |
| Follow by itself | Nobody watches the registry | Not planned before somebody runs this |

**Sysprep comes last, and the template never runs after it.** Then each clone gets a name and
an identity of its own at its first start. A template that ran once more gives all of them the
same. That first start takes minutes, so keep some desktops ready (`pool scale --ready`) and
give `--try` enough time.

**Size.** An image of 15 to 40 GB comes over the network once for each new version. After that,
the storage makes the clones, so it needs fast snapshots. Special formats such as
`zstd:chunked` would make that one copy shorter and change nothing for a person. Leave them.

## Files of a person on Windows

Home disks are for Linux: the desktop has a small part that mounts them, and Windows has
none. So today an ephemeral Windows desktop forgets everything.

| Way | For | Against |
|---|---|---|
| Folders on a file server of the site, by group policy | Known, no work for us | Not the settings of all programs |
| FSLogix: the profile is a disk file on a file server | Made for this | From Microsoft: the site needs the right licence and a file server |
| A home disk of Corral, with a mount part for Windows | One way for all desktops | We would have to write it, and a Windows profile on another disk is not something that Windows supports well |

**Use the first or the second.** They need nothing from Corral. A persistent pool is the third
answer for a few people. Its desktops are then normal Windows computers with their own
updates.

**Licences:** Windows on a server for people who are not at that server needs more than the
licence of a PC. The site has to ask who sells it to them. That is a question before the
first test, not after.

## A site without internet

**Tried, for Linux:** `scripts/kind.sh closed` makes a cluster that never had internet, and
reaches only a registry inside. KubeVirt, a storage driver, Flight Control, the controller
and the follower were installed there. A pool whose desktops update in place joined its
fleet. A pool with a new desktop for each session was made from a bootc image, got two bad
images and a good one from its fleet, and people used it. The first runs found two
things that nobody had listed: the follower could not be told where the image is that makes
the disks, and Corral took `busybox` from Docker Hub to read the result of a build.

A pool was also made from a finished disk in the registry inside, by digest, and its desktop
started. That disk was a small Linux one. A Windows desktop would come in the same way.

The node took all images under their own names from the registry inside, with a mirror
setting of containerd. The computer of the administrator still had internet, for helm and
the YAML of KubeVirt.

The scan ran in a container with no way out, with its data and the keys of Sigstore as
files, and found the signature of a copied image.

The thin client ran in a VM that reached only a server with a certificate of the site's CA.
It opened the page after the CA was in its image.

**Not tried:** real sites, with real switches and PCs, and updates of the thin client from a
registry with such a certificate.

All of this has to come from inside. Names are by digest, so that a copy is the same thing:

| What | Used by | Can it stay inside today? |
|---|---|---|
| KubeVirt, CDI, the snapshot controller, Flight Control | The cluster | Their own guides say how |
| Corral, this controller, the follower | The cluster | Yes, name your copy in `install --image` and in the YAML |
| Images of the desktops: bootc, and the Windows disk | The template, and each update of a bootc desktop | Yes. bootc needs the mirror in `registries.conf` of the image |
| The image that turns a bootc image into a disk | Making a template | `--builder-image` names your copy, or `CORRAL_BOOTC_BUILDER_IMAGE` for Corral itself. `--registry-ca` gives it the CA of your registry. The desktops need that CA in their image, for their own updates |
| Data of grype | `corral bootc-vdi scan` | Yes, `--grype-db-dir`. It refuses data that is too old |
| Trust root of Sigstore | `scan --signer-identity`, `corral plugin install` | Corral: `CORRAL_SIGSTORE_TRUSTED_ROOT`. The scan: `--trusted-root` |
| The thin client, and its updates | The PCs | Yes, a copy of the image. The PCs must know its name |
| Time | Certificates, busy hours | An NTP server inside |

**Unsigned images.** `scan --signer-identity` stops an image before it gets into the fleet. That is a
check of the person or the pipeline who runs it. It does not stop somebody who writes to
the fleet directly. For that, bootc itself has to refuse: the `policy.json` in the desktop image
names who must have signed the next one. For Windows, an admission policy on the
cluster can do the same. Both are settings of the site, and the guide should show them.

## What to build, in this order

1. A test in a kind cluster whose nodes reach only a registry inside. It finds the names that
   we forgot, for Linux, without a Windows licence. **Done.**
2. The list of images with digests, as a file in each release. `images.txt` has ours and the
   one that makes the disks. The test of step 1 fails when a pool needs another one.
3. In Corral: a template VM from a `containerDisk` by digest. It is useful for Linux disks too,
   and CI can test it. **Done** (Corral #1088, and #1089 for `corral windows create`), but
   without a Windows disk to try it.
4. A recipe for the Windows image. **Only when somebody has the licence and runs it.**

Numbers 1 and 2 help every closed site, so they come before anything for Windows.

## What we do not know

- Whether a Windows clone starts within ten minutes after sysprep, on which storage.
- Whether RDP in the browser, the clipboard and the printer work with Windows 11. The CI of
  Corral has only seen a printer in Windows Server 2025.
- How a TPM behaves in a clone. BitLocker and Windows Hello keep keys in it, so leave both
  off in a template.
