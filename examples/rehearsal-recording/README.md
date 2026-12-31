# Rehearsal recording

The script behind the recording in the [project README](../../README.md). It
runs Immich with a folder of photos, backs it up with restic, and records
`refloat rehearse` as it rebuilds the stack from that backup.

## Make it again

You need Docker, `curl`, `jq`, `gifsicle`, the DejaVu Sans Mono font and free
disk space of about four times the size of your photos. From the root of a checkout:

```bash
make tools build
examples/rehearsal-recording/record.sh --photos ~/demo-photos --lab ~/refloat-recording
```

`--photos` is a folder that holds only photos, which are read and never
changed. `--lab` is a new folder for the script's own files: Immich's data, the
restic repository, the recorder and the logs. The two pictures are written to
`docs/assets`, or to the folder given with `--out`.

- After you add or remove photos, run the same command. The script compares
  checksums, and starts over when the photos are not the ones in Immich.
- To record again without looking at the photos, replace `--photos DIR` with
  `--film`.
- To delete the containers, the volumes and the lab folder, run
  `record.sh --remove --lab ~/refloat-recording`.

## What is real, and what is cut

- Every line comes from the commands, in the order they printed it.
  `session.sh` lists the commands, and types them at a steady pace.
- A wait of more than 4 seconds is shortened. A highlighted line takes
  its place and says how long it was. The time stamps and the timings in
  the report are the ones Refloat measured.
- Before the backup, the script checks that the SHA-256 digests of the files
  in Immich and the SHA-1 digests in its database are those of the photos.
- The stack is the official Immich release without its machine learning
  container. `compose.yaml` lists the differences.

## Photos

The published recording was made with photos from
[iNaturalist Open Data](https://github.com/inaturalist/inaturalist-open-data)
that their observers released under
[CC0 1.0](https://creativecommons.org/publicdomain/zero/1.0/). The photos are
not in this repository, and none is visible in the recording.
