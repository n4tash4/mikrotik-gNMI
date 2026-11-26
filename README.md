# mikrotik-gNMI

A gNMI server for RouterOS. One agent runs in a [RouterOS container](https://help.mikrotik.com/docs/display/ROS/Container) and answers for many devices. It serves gNMI over TLS and translates each request into calls to the REST API of the device the request names.

This is a learning skeleton. It exposes one OpenConfig leaf, so you can see Capabilities, Get and Set work end to end before you add models.

| gNMI path | RouterOS REST | Access |
|---|---|---|
| `/system/config/hostname` | `system/identity` field `name` | read, write |
| `/system/state/hostname` | `system/identity` field `name` | read |

Supported RPCs: Capabilities, Get, Set (update and replace). Subscribe and Set delete return `Unimplemented`. A Set with several operations validates all of them first, then applies them in order. RouterOS has no cross-request transaction, so a failure partway through is not rolled back.

## How a request is handled

1. The client sends the device name in the request prefix (`Prefix.Target`), for example `switch1`.
2. The agent appends `TARGET_DOMAIN`, giving `switch1.example.com`, and resolves it.
3. Every address the name resolves to must be inside `ALLOW_CIDRS`. Otherwise the agent refuses with `PermissionDenied`. It connects to the address it checked, so a DNS change between the check and the connection has no effect.
4. The agent calls `https://switch1.example.com/rest/...` and verifies the device's certificate against that name.
5. The client's gNMI `username` and `password` metadata become the HTTP Basic credentials on that call. The agent keeps no accounts and no secrets. RouterOS decides what the user may do.

A target is a single host name: letters, digits and hyphens. A name with a dot, slash, colon or `@` is refused, so a client cannot point the agent outside `TARGET_DOMAIN`. Redirects are never followed.

| Situation | gRPC code |
|---|---|
| No `username` metadata | `Unauthenticated` |
| Device answers 401 | `Unauthenticated` |
| Device answers 403, or 500 `not allowed` or `not enough permissions` | `PermissionDenied` |
| Name resolves outside `ALLOW_CIDRS` | `PermissionDenied` |
| Missing or malformed target | `InvalidArgument` |
| Name does not resolve | `NotFound` |
| Device unreachable or certificate not valid | `Unavailable` |

Capabilities needs no credentials, because it does not contact a device.

## RouterOS requirements

Each device needs `www-ssl` enabled with a certificate that names the device, and a user for each person who calls the agent.

- The user's group needs the `read`, `rest-api` and **`api`** policies, plus `write` to use Set. A REST login also opens an internal API session. Without `api` the device answers `500 not allowed (9)`. A session that already exists keeps working for the inactivity timeout, so a missing `api` policy can look intermittent.
- `api` also lets that user log in to the binary API on port 8728. Restrict the user with `address=`, and restrict the `api` service with its own `address` list.
- A singleton resource such as `system/identity` cannot be changed with `PATCH`, which needs an item id and returns `400 missing or invalid resource identifier`. The client calls `POST system/identity/set` instead.
- RouterOS reports a missing policy as HTTP 500, not 403.

## Configuration

All settings are environment variables.

| Variable | Required | Meaning |
|---|---|---|
| `TARGET_DOMAIN` | yes | Appended to the target, for example `example.com`. |
| `ALLOW_CIDRS` | yes | Comma-separated networks the target must resolve into, for example `10.0.10.0/24`. |
| `TARGET_PORT` | no | REST port. Default `443`. |
| `ROUTEROS_CA_FILE` | no | PEM file with extra CA certificates for device certificates, for example a staging CA. The system roots stay trusted. |
| `GNMI_LISTEN` | no | Listen address. Default `:9339`. |
| `TLS_CERT`, `TLS_KEY` | no | PEM files for the gNMI server. Defaults `/certs/tls.crt` and `/certs/tls.key`. |

## TLS for the agent

The agent needs one certificate and private key to serve gNMI. Devices need none for the agent, because it only verifies their public certificates. The key must be an unencrypted PEM file.

RouterOS exports a private key only when you give a passphrase, and then encrypts it. Export the certificate, copy `.crt` and `.key` to a workstation, run `openssl pkey -in x.key -passin pass:<passphrase> -out tls.key`, upload `tls.crt` and `tls.key` to `storage/container-data/gnmi/certs/`, and delete the encrypted export from the router and the workstation. `/file set ... name=` creates missing directories. Re-export when the certificate renews, then restart the container. The certificate must name the host that clients connect to.

`tls.crt` must contain the full chain, leaf first. Let's Encrypt's current hierarchy needs two intermediates (`YE1`, then the cross-signed `Root YE`) so that clients holding only an ISRG root can verify it. Export each from the router's certificate store (`...-fullchain.pem_1`, `_2`) and append them. If clients report `unable to get local issuer certificate`, the chain is incomplete.

When the certificate renews, the agent keeps serving the old copy until you replace the files and restart the container.

The agent has no plaintext mode. gNMI sends the password in request metadata.

## Layout

| Path | Purpose |
|---|---|
| `cmd/gnmi-agent` | `main`: reads env, loads the TLS key pair, starts the server. |
| `internal/gnmisrv` | gNMI service, credential pass-through, the table of exposed leaves (`paths.go`). |
| `internal/routeros` | Target resolution, allow list, and the REST client. |
| `rsc/` | Example RouterOS deploy script. |

To expose another leaf, add a row to `leaves` in `internal/gnmisrv/paths.go`.

## Build and test

```sh
go test ./...
./build.sh          # writes gnmi-arm64.tar and gnmi-arm32.tar (needs Docker Buildx and skopeo)
./build.sh arm32    # one architecture only
```

The image is `FROM scratch` with one static binary and a CA bundle, so the agent can verify device certificates. A scratch image has no trust store of its own. `arm64` is for the router and switches. `arm32` is `linux/arm/v5` (`GOARM=5`, soft-float) for the hAPs. Both are pure Go with `CGO_ENABLED=0`. The binary is about 12 MB.

## Try it from a workstation

With [gnmic](https://gnmic.openconfig.net):

```sh
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' get --target switch1 --path /system/config/hostname
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' set --target switch1 \
    --update-path /system/config/hostname --update-value new-name
```

`alice` is a RouterOS user on `switch1`. The same name and password must work on each device you target.

## DNS

The agent resolves target names with the resolver you give the container (`dns=` in RouterOS). That resolver must know your device names. A wildcard DNS record makes every typo resolve to some address; the allow list then refuses it with `PermissionDenied` instead of `NotFound`.

## Network placement

Run the agent where it can reach the management network and where only management hosts can reach it. A RouterOS container sits on its own veth, so allow the veth in the firewall to the management subnet and nothing more. The agent sees every caller's password in memory, so keep it off untrusted networks.
