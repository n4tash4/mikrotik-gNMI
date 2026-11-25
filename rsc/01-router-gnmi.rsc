# Deploy the gNMI agent as a RouterOS container.
# Example values: container 10.0.20.6 on bridge-containers (gateway 10.0.20.1),
# router certificate "router-tls". Replace with your own. Check
# /interface/veth print and /ip arp print before choosing the address.
/import file-name=secrets.local.rsc

# 1. Read-only API user for the agent. Widen the policy when you add writable leaves.
/user group add name=gnmi-agent policy=read,write,rest-api,!local,!telnet,!ssh,!ftp,!reboot,!policy,!test,!winbox,!password,!web,!sniff,!sensitive,!api,!romon
/user add name=gnmi group=gnmi-agent password=$gnmiRosPassword address=10.0.20.6/32 comment="gnmi agent"

# 2. Export the router's own certificate and key (unencrypted) for the agent.
# RouterOS exports the private key only when a passphrase is given, and the key
# is then encrypted. Export, copy both files to a workstation, decrypt with
# "openssl pkey -in x.key -passin pass:<pp> -out tls.key", upload tls.crt and
# tls.key, then delete the encrypted export from the router and the workstation.
# /file set [find where name="tls.crt"] name="storage/container-data/gnmi/certs/tls.crt"
# renames and creates the missing directories.

# 3. Network.
/interface veth add name=veth-gnmi address=10.0.20.6/24 gateway=10.0.20.1
/interface bridge port add bridge=bridge-containers interface=veth-gnmi
# The agent reaches REST on the gateway address. Allow only it.
/ip service set www disabled=no address=10.0.20.6/32
/ip firewall filter add chain=input action=accept protocol=tcp dst-port=80 src-address=10.0.20.6 place-before=0 comment="gnmi agent to REST"
# Clients reach gNMI on tcp/9339 at the container address. Restrict it to your management network.
# Example: /ip firewall filter add chain=forward action=accept protocol=tcp dst-port=9339 src-address=10.0.10.0/24 dst-address=10.0.20.6

# 4. Container.
/container envs add list=gnmi key=ROUTEROS_URL value="http://10.0.20.1/rest"
/container envs add list=gnmi key=ROUTEROS_USER value=gnmi
/container envs add list=gnmi key=ROUTEROS_PASSWORD value=$gnmiRosPassword
/container envs add list=gnmi key=GNMI_USERNAME value=gnmi
/container envs add list=gnmi key=GNMI_PASSWORD value=$gnmiPassword
/container mounts add list=gnmi-certs src=/storage/container-data/gnmi/certs dst=/certs
/container add file=storage/gnmi-arm64.tar interface=veth-gnmi envlist=gnmi mountlists=gnmi-certs \
    root-dir=/storage/containers/gnmi hostname=gnmi logging=yes start-on-boot=yes comment="gNMI agent"
