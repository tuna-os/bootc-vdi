# ADR-0001: Where the files of a person are

**Status:** Proposed, 2026-12-30. It writes down how Corral and this project work now, and
what we do not build. **Tracks:** [#34](https://github.com/tuna-os/bootc-vdi/issues/34)

## Decision

A desktop has four layers, and each has one owner:

| Layer | Where it is | Who changes it | After a new image |
|---|---|---|---|
| System | The bootc image, by digest | Who builds the image | New |
| Settings of the computer | The image. For desktops that people keep also the fleet in Flight Control | Who runs the pool | New |
| Files of the person | A home disk: a block PVC for each person and pool | The person | **The same** |
| Secrets | Nowhere by default. A Secret in the cluster gives the desktop only a name, and no password | Corral, for each session | New |

**The home disk is the answer to "FSLogix for Linux".** The whole home folder is on it, so no
program has to know about it, and nothing is copied at the start or the end of a session.

## The ways that we compared

| | Block PVC, attached to the desktop (**chosen**) | Shared folder: virtiofs or NFS on an RWX PVC | Sync to S3 or OCI |
|---|---|---|---|
| Start of a session | Attach a disk, no copy | Mount, no copy | Copy down, longer with more files |
| Browser profiles, SQLite, keyrings | A local file system, as programs expect | File locks and many small files are the weak side of network file systems | A copy of an open database can be broken |
| Two desktops at once | No. The second one is refused | Possible, and programs that expect one computer break | Possible, and the last one wins |
| Storage | Every CSI driver, but it must reach all nodes | Needs RWX. virtiofs with live migration needs more of KubeVirt | Any S3, and keys for it in each desktop |
| A desktop dies | The files are there up to the last write | The same | What was not copied is gone |
| Keeps people apart | The desktop sees one disk | The server must check who asks | The keys must |

Sync has one good use: a person takes a few settings to another pool or another cluster. They
can do that with git or a tool of their own. We do not build it.

An encrypted disk (LUKS) needs a key at the start, before anybody signs in. It would come
from the same cluster as the disk, so an admin of the cluster could read both. Encryption
of the storage protects against a stolen disk, and costs no key in the desktop. Take that.

## The kinds of pool

| Pool | Files after the session | Files after a new image |
|---|---|---|
| `--ephemeral` | Gone, with the disk of the desktop | Gone |
| `--ephemeral --home-size` | `/home` stays. All else is gone | `/home` stays |
| Desktops that people keep | All stay | All stay. bootc changes the system and keeps `/var` and `/etc` |

People who keep their desktop have no second copy of their files. For most people, the
second row is the better one.

## Kiosk: a pool that keeps nothing

For a reading room or an exam, use `--ephemeral` without `--home-size`.

**Promised:** when the claim ends, Corral deletes the VM with its disk and clones a new one
from the template, which never ran. The next person gets no file, account or browser session
of the one before. If the VM does not stop, nobody else gets it.

**Not promised:**

- Deleted blocks are gone in the view of Kubernetes. Whether the storage writes over them is
  up to the storage.
- The memory of the VM is on a node while it runs, and in its swap if it has any.
- What a person sent out is out: mail, uploads, a shared folder, a USB stick. The
  [rules of a pool](https://github.com/tuna-os/corral/blob/main/docs/vdi.md#rules-for-the-clipboard-files-and-devices)
  can close some of these ways.
- The console of a guest that logs what people do is in the log of its Pod.
- A session that nobody ends goes on. Set an idle time and a longest time for the pool.

## Backup

A new image, a new desktop, and `corral vdi pool delete` leave home disks alone. Only
`corral vdi home delete` deletes one, or the end of the namespace. So a backup is for a
storage that breaks and for files that a person deleted.

- **Back up the PVCs with the label `corral.dev/vdi-home`**, with their annotations: these
  say whose disk it is. The desktops themselves need no backup.
- A snapshot during a session is like a computer that lost its power: the file system
  repairs itself, and an open database may not. Take them at night, or after a release.
- **To give a disk back**, the PVC needs its old name, labels and annotations, and its
  person must have no desktop at that time. [Back up home disks](../backup.md) has the
  commands.
- For desktops that people keep, back up the disk of each VM.

## What is tested

`scripts/kind.sh desktop` signs two people in to GNOME desktops on a cluster:

- A file of Ana is there on her next desktop, which is another VM.
- It is there after the image of the pool changed.
- Ben sees neither the file nor the account of Ana.
- Her disk is deleted and made again from a snapshot, and her file is there.

Not tested: several nodes with shared storage, a backup in another place, and that no
block of a deleted disk can be read.

## Open

- A person with two pools has two home disks. One disk for both would need both images to
  agree on versions of GNOME and Firefox: an older one can refuse the profile of a newer
  one. The same happens when a pool goes back to an old image.
- Windows has no home disk in Corral. See
  [#31](https://github.com/tuna-os/bootc-vdi/issues/31).
- Secrets that a desktop needs before a person signs in, such as for a VPN, have no place
  yet. systemd credentials would fit. KubeVirt cannot hand them over without a hook.
