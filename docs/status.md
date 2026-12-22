# Status endpoint

`GET /api/status` lets another program watch the host without a login. It reports processor and
memory use, the disks the UI shows, mdadm array health, and which containers are running. It takes
no input and changes nothing, and its key opens no other route.

It is off until you set a key. Veery only needs the key's SHA-256, so the key itself does not have
to be in your compose file:

```sh
key=$(openssl rand -hex 32)
printf %s "$key" | sha256sum   # VEERY_STATUS_KEY_SHA256
```

Use a long random key like this one. A short or guessable key can be worked out from its hash.

```sh
curl -H "Authorization: Bearer $key" https://veery.example.com/api/status
```

```json
{
  "at": 1767225600,
  "cpuPercent": 12.5,
  "memUsed": 8589934592,
  "memTotal": 34359738368,
  "disks": [{ "mount": "/", "used": 1, "total": 2 }],
  "raid": [
    { "name": "md0", "state": "healthy", "devicesUp": 4, "devicesTotal": 4, "syncAction": "idle", "syncPercent": 0 }
  ],
  "services": [{ "name": "plex", "stack": "media", "status": "running" }],
  "servicesKnown": true
}
```

- `at` is when the host numbers were sampled (Unix seconds). They refresh on Veery's poll interval.
- `raid[].state` is `healthy`, `degraded`, `recovering` or `failed`.
- `services[].status` is `running`, `stopped`, `needs_attention`, `updating` or `missing`.
- `servicesKnown` is `false` when Docker did not answer, in which case `services` is empty.

| Status | Meaning |
| ------ | ------- |
| 401 | The key is wrong or missing. |
| 404 | No key is configured. |
| 503 | Veery just started and has no numbers yet. |
