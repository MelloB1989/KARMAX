# Waking a stopped build host

A build VM made with `fleet-gcp up build NAME --idle-stop 30m` stops itself when idle. Give its
`build_hosts` entry a `wake` argv and fleetd starts it again when a job needs it.

```yaml
build_hosts:
  build-1:
    exec: [docker, --context, build-1]
    ssh: fleet@build-1
    host_key: "ssh-ed25519 AAAA…"
    wake: [fleet-gcp, start, <vm>, --zone, <zone>, --project, <project>]   # falls back across spot machine types
    wake_timeout: 5m          # optional, default 5m
```

`fleet-gcp ssh-config NAME --role build` prints the `wake:` line ready to paste.

## Behaviour

- `wake` is an exec argv, no shell. It runs with only `PATH`, `HOME` and `CLOUDSDK_*` from fleetd's
  environment. Its output is capped at 4 KiB and goes to fleetd's log.
- A job whose host does not answer `docker version` stays queued. fleetd runs `wake` once, then
  polls every 10s until the host answers or `wake_timeout` passes. Meanwhile `fleetctl jobs` and the
  TUI show `waking build-1`.
- After a wake ends without the host answering, the next one waits 2m.
- Three failed wakes in a row alert the operator once; a wake that works resets the count.
- A host with no `wake` behaves as before: jobs queue and the capacity alert fires.

## The service account

The machine that runs fleetd needs `gcloud` logged in as a service account that may only start and
read this one VM, through a custom role. Placeholders: `<project>`, `<zone>`, `<vm>`.

```sh
gcloud iam roles create fleetWakeBuild --project <project> \
  --title "Fleet build host wake" \
  --permissions compute.instances.start,compute.instances.get,compute.instances.setMachineType,compute.machineTypes.list,compute.machineTypes.get,compute.zoneOperations.get
# fleet-gcp start's type fallback needs setMachineType (on the VM) and the machine-type and
# operation reads (project scope: grant a second role with just those reads to the project);
# --ondemand-fallback also needs compute.instances.setScheduling.

gcloud iam service-accounts create fleet-wake --project <project> \
  --display-name "fleetd build host wake"

# bind the role to that one VM only
gcloud compute instances add-iam-policy-binding <vm> --project <project> --zone <zone> \
  --member serviceAccount:fleet-wake@<project>.iam.gserviceaccount.com \
  --role projects/<project>/roles/fleetWakeBuild

# on the machine that runs fleetd, as the user fleetd runs as
gcloud iam service-accounts keys create ~/fleet-wake-key.json \
  --iam-account fleet-wake@<project>.iam.gserviceaccount.com
gcloud auth activate-service-account --key-file ~/fleet-wake-key.json
rm ~/fleet-wake-key.json
```

Check it with `gcloud compute instances start <vm> --zone <zone> --project <project> --quiet`. The
account has no other permission: it cannot stop, delete, create or ssh into any VM, and changes only the type of the VMs it is bound to.
