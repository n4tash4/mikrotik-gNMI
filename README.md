# mikrotik-gNMI

A gNMI server for RouterOS. One agent runs in a [RouterOS container](https://help.mikrotik.com/docs/display/ROS/Container) and answers for many devices. It serves gNMI over TLS and translates each request into calls to the REST API of the device the request names.

It covers the parts of OpenConfig that map directly onto RouterOS. Anything that needs a complicated translation between the two (VLANs, bridges, routing, firewall) is left out for now.

## What it exposes

| OpenConfig path | RouterOS REST | Writable leaves |
|---|---|---|
| `/system/config`, `/system/state` (hostname, software-version, boot-time, current-datetime) | `system/identity`, `system/resource`, `system/clock` | `hostname` |
| `/system/clock` (timezone-name) | `system/clock` | `timezone-name` |
| `/system/memory/state/physical`, `/system/cpus/cpu[index=ALL]/state/total/instant` | `system/resource` | |
| `/system/ntp` (enabled, servers) | `system/ntp/client` | `enabled` |
| `/system/dns/servers` | `ip/dns` (static and dynamic servers) | |
| `/system/aaa/authentication/users/user` (username, role) | `user` (role is the RouterOS group) | |
| `/components/component[name=chassis]` (description, mfg-name, part-no, serial-no, software-version) | `system/resource`, `system/routerboard` | |
| `/interfaces/interface` (name, type, description, enabled, mtu, admin-status, oper-status, counters) | `interface` | `description`, `enabled`, `mtu` |
| `/interfaces/interface/ethernet/state/mac-address` | `interface`, ethernet only | |
| `.../subinterfaces/subinterface[index=0]/ipv4/addresses`, `ipv6/addresses` | `ip/address`, `ipv6/address` | |
| `.../subinterfaces/subinterface[index=0]/ipv4/neighbors`, `ipv6/neighbors` | `ip/arp`, `ipv6/neighbor` | |

Supported RPCs:

- **Capabilities**, which needs no credentials.
- **Get**, with any path in the table, a parent container, or `/` for everything. List keys filter (`interface[name=ether1]`), and a missing key or `*` selects every entry. `type` CONFIG or STATE limits the result to `config` or `state` leaves.
- **Set**, with update and replace on the writable leaves. Every operation is checked before anything is written, and writes to the same RouterOS record go out as one call. RouterOS has no transaction across calls, so a failure while writing is not rolled back. Delete returns `Unimplemented`.
- **Subscribe**, in ONCE, POLL and STREAM mode. STREAM supports SAMPLE (and TARGET_DEFINED, which samples). ON_CHANGE is refused, because the REST API cannot push changes. Each sample is a set of REST calls, so `sample_interval` must be at least 5 seconds. The default is 10 seconds.

Encodings: JSON_IETF, JSON and PROTO. JSON_IETF follows RFC 7951: 64-bit counters are strings, and identities carry their module (`"iana-if-type:ethernetCsmacd"`).

### How values are mapped

- RouterOS has no subinterfaces in the OpenConfig sense. Every address and neighbour is reported on `subinterface[index=0]` of the interface it is configured on, including VLAN interfaces.
- `type` maps the RouterOS interface type to an `iana-if-type` identity (`ether` is `ethernetCsmacd`, `vlan` is `l2vlan`, `wifi` is `ieee80211`). Unknown types are `other`.
- `oper-status` is `UP` when the interface is running and not disabled. `admin-status` follows `disabled`.
- `config/mtu` is the configured MTU. `state/mtu` is `actual-mtu`.
- RouterOS leaves a counter out of the REST reply when it is zero. Those counters read as 0.
- `boot-time` is the agent's clock minus the device's uptime, rounded to a second.
- `/system/cpus/cpu[index=ALL]` is the average load. RouterOS REST does not report per-core load.
- An address learned dynamically appears under `config` as well as `state`, because RouterOS lists both kinds in one table.

To expose another leaf, add it in `internal/model`. Each leaf names its REST resource, how its list keys come from a record, how its value is read, and, for a writable leaf, which RouterOS fields a new value sets.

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
| `TLS_CERT`, `TLS_KEY` | no | PEM files for the gNMI server, or patterns with `*` such as `/le/fullchain*.pem`. Defaults `/certs/tls.crt` and `/certs/tls.key`. |
| `TLS_RELOAD_SECONDS` | no | How often to look for a newer certificate. Default `60`. |

## TLS for the agent

The agent needs one certificate and private key to serve gNMI. Devices need none for the agent, because it only verifies their public certificates. The key must be an unencrypted PEM file. There is no plaintext mode, because gNMI sends the password in request metadata.

### Automatic renewal with certbot-multidevice

If the router's certificate comes from [mikrotik-certbot-multidevice](https://github.com/n4tash4/mikrotik-certbot-multidevice), the agent can read certbot's own files and follow renewals with no extra step. certbot never overwrites a certificate. It writes `fullchainN.pem` and `privkeyN.pem` with a higher `N` into `archive/<name>/`.

1. Mount that one lineage directory read-only into the agent container. Mount only this directory, not all of `/etc/letsencrypt`, which holds the keys of every device.
2. Set `TLS_CERT=/le/fullchain*.pem` and `TLS_KEY=/le/privkey*.pem`.

The agent serves the pair with the highest number that has both files. It looks for a newer pair every `TLS_RELOAD_SECONDS` (default 60), on the next new connection. If the newer files fail to load, it logs the error and keeps serving the current certificate. `fullchainN.pem` already holds the whole chain, which clients need.

The first renewal happens about 30 days before expiry. The container log shows `tls: serving ... valid until ...` at start and after each reload.

### Fixed files

A pattern without `*`, `?` or `[` names one file. The agent reloads it when its modification time changes, so replacing the files in place also works. The files must contain the full chain, leaf first. Let's Encrypt's current hierarchy needs two intermediates (`YE1`, then the cross-signed `Root YE`) so that clients holding only an ISRG root can verify it. If clients report `unable to get local issuer certificate`, the chain is incomplete.

RouterOS exports a private key only when you give a passphrase, and then encrypts it, so this route needs `openssl pkey -in x.key -passin pass:<passphrase> -out tls.key` on a workstation. Delete the encrypted export and the decrypted key afterwards. Prefer the certbot route above.

## Layout

| Path | Purpose |
|---|---|
| `cmd/gnmi-agent` | `main`: reads env, loads the TLS key pair, starts the server. |
| `internal/gnmisrv` | gNMI service, Subscribe, credential pass-through, error mapping. |
| `internal/model` | The OpenConfig to RouterOS mapping, path matching, value conversion and Set planning. |
| `internal/routeros` | Target resolution, allow list, and the REST client. |
| `internal/tlsreload` | Serves the newest certificate pair and reloads it without a restart. |
| `rsc/` | Example RouterOS deploy script. |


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
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' get --target switch1 \
    --path '/interfaces/interface[name=ether1]/state/counters' --format flat
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' set --target switch1 \
    --update-path '/interfaces/interface[name=ether2]/config/description' --update-value spare \
    --update-path '/interfaces/interface[name=ether2]/config/enabled' --update-value false
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' subscribe --target switch1 \
    --mode stream --stream-mode sample --sample-interval 10s \
    --path '/interfaces/interface/state/counters/in-octets'
```

`alice` is a RouterOS user on `switch1`. The same name and password must work on each device you target.

## DNS

The agent resolves target names with the resolver you give the container (`dns=` in RouterOS). That resolver must know your device names. A wildcard DNS record makes every typo resolve to some address; the allow list then refuses it with `PermissionDenied` instead of `NotFound`.

## Network placement

Run the agent where it can reach the management network and where only management hosts can reach it. A RouterOS container sits on its own veth, so allow the veth in the firewall to the management subnet and nothing more. The agent sees every caller's password in memory, so keep it off untrusted networks.
