# mikrotik-gNMI

A gNMI server for RouterOS. It runs in a [RouterOS container](https://help.mikrotik.com/docs/display/ROS/Container), serves gNMI over TLS, and translates requests into calls to the router's REST API.

This is a learning skeleton. It exposes one OpenConfig leaf, so you can see Capabilities, Get and Set work end to end before you add models.

| gNMI path | RouterOS REST | Access |
|---|---|---|
| `/system/config/hostname` | `system/identity` field `name` | read, write |
| `/system/state/hostname` | `system/identity` field `name` | read |

Supported RPCs: Capabilities, Get, Set (update and replace). Subscribe returns `Unimplemented`. Set delete returns `Unimplemented`. A Set with several operations validates all of them first, then applies them in order. RouterOS has no cross-request transaction, so a failure partway through is not rolled back.

## Layout

| Path | Purpose |
|---|---|
| `cmd/gnmi-agent` | `main`: reads env, loads TLS key pair, starts the server. |
| `internal/gnmisrv` | gNMI service, username/password check, the table of exposed leaves (`paths.go`). |
| `internal/routeros` | REST client. |
| `rsc/` | Example RouterOS deploy script. |

To expose another leaf, add a row to `leaves` in `internal/gnmisrv/paths.go`.

## Configuration

All settings are environment variables.

| Variable | Required | Meaning |
|---|---|---|
| `ROUTEROS_URL` | yes | REST base URL, for example `http://10.0.20.1/rest`. |
| `ROUTEROS_USER`, `ROUTEROS_PASSWORD` | yes | RouterOS account the agent uses. |
| `ROUTEROS_INSECURE_TLS` | no | `1` skips certificate verification when `ROUTEROS_URL` is https. |
| `GNMI_USERNAME`, `GNMI_PASSWORD` | yes | Credentials gNMI clients send as `username` and `password` metadata. |
| `GNMI_LISTEN` | no | Listen address. Default `:9339`. |
| `TLS_CERT`, `TLS_KEY` | no | PEM files. Defaults `/certs/tls.crt` and `/certs/tls.key`. |

## About 127.0.0.1

A RouterOS container has its own network namespace on a veth. Inside the container, `127.0.0.1` is the container, not the router. The agent reaches REST at the veth gateway address (`10.0.20.1` in the example), so the router's `www` service must accept connections from the container, and the input firewall must allow it. `rsc/01-router-gnmi.rsc` restricts both to the container's address. The REST call crosses an internal bridge and never leaves the device.

The binary API (port 8728) is not used.

## TLS with the router's certificate

The agent presents a certificate you export from the router's certificate store, so gNMI clients can trust the same CA as for the router's other services.

```
/certificate export-certificate <name> type=pem export-passphrase=<passphrase> file-name=gnmi-tls
```

RouterOS exports the private key only when you give a passphrase, and it encrypts the key. The agent needs an unencrypted PEM key, so copy `gnmi-tls.crt` and `gnmi-tls.key` to a workstation, run `openssl pkey -in gnmi-tls.key -passin pass:<passphrase> -out tls.key`, and upload `tls.crt` and `tls.key` to the router. Move them into `storage/container-data/gnmi/certs/` with `/file set ... name=`, which creates the directories. Delete the encrypted export from the router and the workstation. The unencrypted key is on disk, so keep the directory mounted read-only to this container and nowhere else. The certificate's subject alternative names must include the name or address clients connect to. Re-export after the router renews the certificate, then restart the container.

## Build and test

```sh
go test ./...
./build.sh          # writes gnmi-arm64.tar and gnmi-arm32.tar (needs Docker Buildx and skopeo)
./build.sh arm32    # one architecture only
```

The image is `FROM scratch` with one static binary. `arm64` targets the router and switches. `arm32` is `linux/arm/v5` (`GOARM=5`, soft-float) for the hAPs. Both are pure Go with `CGO_ENABLED=0`. The binary is about 12 MB, so check free memory on the hAP before deploying.

## Try it from a workstation

With [gnmic](https://gnmic.openconfig.net):

```sh
gnmic -a 10.0.20.6:9339 -u gnmi -p '<gnmi-client-password>' --tls-ca ca.crt capabilities
gnmic -a 10.0.20.6:9339 -u gnmi -p '<gnmi-client-password>' --tls-ca ca.crt get --path /system/config/hostname
gnmic -a 10.0.20.6:9339 -u gnmi -p '<gnmi-client-password>' --tls-ca ca.crt set --update-path /system/config/hostname --update-value new-name
```

Note that gNMI sends the password in request metadata, which is why TLS is mandatory here. The agent has no plaintext mode.

## RouterOS REST notes

- A singleton resource such as `system/identity` cannot be changed with `PATCH`, which needs an item id and returns `400 missing or invalid resource identifier`. The client calls `POST system/identity/set` instead.
- `/user group set policy=` merges with the existing policy. List the denied policies explicitly (`!sensitive` and so on) when you narrow a group.
