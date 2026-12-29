# The devp2p command

The devp2p command line tool is a utility for low-level peer-to-peer debugging and
protocol development purposes. It can do many things.

### QNR Decoding

Use `devp2p qnrdump <base64>` to verify and display a QRL Node Record.

### Node Key Management

The `devp2p key ...` command family deals with node key files.

Run `devp2p key generate mynode.key` to create a new node key in the `mynode.key` file.
A node key is the seed of a Falcon-1024 key, 48 bytes in hex.

Run `devp2p key to-qnode mynode.key -ip 127.0.0.1 -tcp 30303` to create a qnode:// URL
corresponding to the given node key and address information. The URL contains the node
ID, which is a hash of the public key.

### Maintaining DNS Discovery Node Lists

The devp2p command can create and publish DNS discovery node lists.

Run `devp2p dns sign <directory> <keyfile>` to update the signature of a DNS discovery tree.
The key file is a node key file, as created by `devp2p key generate`. The command stores
the URL of the tree, its public key and the signature in `qnrtree-info.json`. The URL
contains the hash of the public key, and the key is published in a TXT record of the tree.

The nodes of a tree are published as qnode:// URLs. A node of `nodes.json` can be given
as a URL or as a node record.

Run `devp2p dns sync <qnrtree-URL>` to download a complete DNS discovery tree.

Run `devp2p dns to-cloudflare <directory>` to publish a tree to CloudFlare DNS.

Run `devp2p dns to-route53 <directory>` to publish a tree to Amazon Route53.

You can find more information about these commands in the [DNS Discovery Setup Guide][dns-tutorial].

### Node Set Utilities

There are several commands for working with JSON node set files. These files are generated
by the discovery crawlers and DNS client commands. Node sets also used as the input of the
DNS deployer commands.

Run `devp2p nodeset info <nodes.json>` to display statistics of a node set.

Run `devp2p nodeset filter <nodes.json> <filter flags...>` to write a new, filtered node
set to standard output. The following filters are supported:

- `-limit <N>` limits the output set to N entries, taking the top N nodes by score
- `-ip <CIDR>` filters nodes by IP subnet
- `-min-age <duration>` filters nodes by 'first seen' time
- `-qrl-network <mainnet>` filters nodes by "qrl" QNR entry
- `-snap` filters nodes by snap protocol support
- `-dialable` filters nodes that have a TCP port

For example, given a node set in `nodes.json`, you could create a filtered set containing
up to 20 qrl mainnet nodes which also support snap sync using this command:

    devp2p nodeset filter nodes.json -qrl-network mainnet -snap -limit 20

### Discovery Utilities

The `devp2p discv5 ...` command family deals with the node discovery protocol. The
protocol is derived from [Node Discovery v5][discv5] and uses post-quantum cryptography:
ML-KEM-1024 for the key agreement and Falcon-1024 for the node identity.

Run `devp2p discv5 ping <qnode/QNR>` to ping a node.

Run `devp2p discv5 requestqnr <qnode/QNR>` to request the node record of a node.

Run `devp2p discv5 resolve <qnode/QNR>` to find the most recent node record of a node in
the DHT.

Run `devp2p discv5 listen` to run a discovery node.

Run `devp2p discv5 crawl <nodes.json path>` to create or update a JSON node set.

Run `devp2p discv5 resolve-json <nodes.json path> [ <qnode/QNR> ... ]` to request the
records of the nodes in a JSON node set again.

### Discovery Test Suite

The devp2p command also contains an interactive test suite for the discovery protocol.

To run these tests against your implementation, you need to set up a networking
environment where two separate UDP listening addresses are available on the same machine.
The two listening addresses must also be routed such that they are able to reach the node
you want to test.

For example, if you want to run the test on your local host, and the node under test is
also on the local host, you need to assign two IP addresses (or a larger range) to your
loopback interface. On macOS, this can be done by executing the following command:

    sudo ifconfig lo0 add 127.0.0.2

You can now run the test suite as follows: Start the node under test first, ensuring
that it won't talk to the Internet (i.e. disable bootstrapping). An easy way to prevent
unintended connections to the global DHT is listening on `127.0.0.1`.

Now get the QNR or the qnode URL of your node and store it in the `NODE` environment
variable.

Start the test by running `devp2p discv5 test -listen1 127.0.0.1 -listen2 127.0.0.2 $NODE`.

### QRL Protocol Test Suite

The QRL Protocol test suite is a conformance test suite for the qrl protocol.

To run the qrl protocol test suite against your implementation, the node needs to be initialized
with our test chain. The chain files are located in `./cmd/devp2p/internal/qrltest/testdata`.

1. initialize the gqrl node with the `genesis.json` file
2. import blocks from `chain.rlp`
3. run the client using the resulting database. For gqrl, use a command like the one below:

    gqrl \
        --datadir <datadir>            \
        --nodiscover                   \
        --nat=none                     \
        --networkid 19763              \
        --verbosity 5                  \
        --authrpc.jwtsecret jwt.secret

The tests also require access to the Engine API. For a remote node, use an
`https://` URL with TLS 1.3, ML-KEM-1024 and an ML-DSA-87 certificate chain
trusted by the test machine. HTTP is allowed only on loopback. Supply the
final endpoint because the client rejects redirects.

The test suite can now be executed using the devp2p tool.

    devp2p rlpx qrl-test \
        --chain internal/qrltest/testdata   \
        --node qnode://....                 \
        --engineapi http://127.0.0.1:8551   \
        --jwtsecret $(cat jwt.secret)

Repeat the above process (re-initialising the node) in order to run the QRL Protocol test suite again.

[eth]: https://github.com/ethereum/network-specs/blob/master/execution/eth.md
[dns-tutorial]: https://geth.ethereum.org/docs/developers/geth-developer/dns-discovery-setup
[discv5]: https://github.com/ethereum/network-specs/blob/master/discovery/discv5/discv5.md
