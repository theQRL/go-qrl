# GraphQL request limits

GraphQL is enabled explicitly with `--graphql` on the HTTP server.

`--graphql.maxconcurrent` (default 4) limits complete GraphQL operations before
body parsing and execution. Slots remain occupied through response writing,
including gzip completion. Excess operations receive HTTP 429 with a GraphQL
error. This pool is independent of `--rpc.logmaxconcurrent`: ordinary GraphQL
queries remain available when RPC log capacity is full. GraphQL log fields still
use the existing shared RPC log-request and scan limits. Zero disables the
corresponding concurrency limit.

`--rpc.logquerylimit` bounds the address list and each list of alternative
topics in `logs` and `block.logs`. Both fields accept up to four topic positions.
`--rpc.rangelimit` bounds the difference between the resolved end and start
blocks in `logs`. Setting either flag to zero disables that configurable limit.
The GraphQL work budget still counts every block in the inclusive range.

`--rpc.logmaxresults` applies cumulatively to log results across an operation,
including aliases, fragments, block logs and transaction logs. Each returned
occurrence counts, even if it selects the same log again. Topics do not consume
this log-count allowance. Raising the flag raises the allowance; zero disables
it. There is no additional fixed 10,000-item ceiling. The separate GraphQL work
and byte settings still apply.

`--rpc.logmaxbytes` bounds cumulative estimated log bytes and the operation's
estimated response bytes. Response accounting uses scalar-type widths, selected
field keys, actual byte payload and big-integer lengths, and list delimiters.
Introspection is measured from the selected static schema data before execution,
without assembling its response. A final encoded-size check covers the response
envelope and errors. Estimates remain conservative: skipped selections, deprecated
metadata and the widest alternative alias selection may be reserved. Small error
responses are returned even for tiny caps. Zero disables the response and log-byte
limits, independently of the retained-data limit below.

`--graphql.maxretainedbytes` (default 134,217,728 bytes / 128 MiB; zero disables it)
separately bounds estimated backend data retained by an operation. Headers, full
blocks, receipts, transactions and logs are charged before resolvers cache them,
even when only a small scalar such as `transactionCount` is selected. Accounting
includes decoded structs, backing-array
capacities, transaction signatures and public keys, and big integers. It reserves
twice that storage plus 64 bytes per tracked object for allocation, resolver and
accounting overhead. Shared object pointers count once; independently decoded
copies count separately. Pending transactions are included: request references
can keep them alive after the pool removes or replaces them.

The default retained-data allowance accommodates multiple full blocks and the
default pending pool for ordinary transfers, while preserving the 25 MB default
response limit. With the 2x headroom it allows roughly 64 MiB of decoded backing
storage per operation, or 256 MiB across the four default admission slots, before
responses and temporary allocations. These are estimates, not heap guarantees.
Changing or disabling either byte limit does not change the other.

`--graphql.maxwork` (default 1,000,000; zero disables it) separately limits resolver
and result-expansion work. A field costs one unit plus its immediate child-field
width. A list reserves one unit plus that width for each item before allocating
result wrappers or starting child resolvers. Scalar lists, including topics,
consume work and bytes, but have no separate item cap. Merged selections are
accounted within their parent; independent aliases do not multiply each other's
cost. The tracer cannot distinguish aliases with the same field name, so it uses
the widest alternative within that selection scope, rather than summing them.

Log queries also reserve one work unit per block in their resolved inclusive
range before scanning starts, including blocks skipped by bloom filtering and
ranges with no matches. Block and transaction log filters reserve one block.
Matching results are charged separately. This reservation applies only to
GraphQL; RPC log-query behavior is unchanged.

Mutations reserve the work and successful response size of all root fields,
including the response envelope, before submitting any transactions. Repeated
selections of the same alias are merged; skipped fields are conservatively
included. This prevents predictable budget failures after partial submission.
It does not make mutations transactional: backend failures or timeouts can still
occur after an earlier field has submitted a transaction.

The GraphQL settings can also be configured as `Node.GraphQLMaxConcurrent`,
`Node.GraphQLMaxWork` and `Node.GraphQLMaxRetainedBytes` in TOML. Explicit zero
values are retained by `dumpconfig`.

The following structural limits apply independently of the configurable limits:

- 5 MiB request bodies and 4,096 tokens after conservative fragment expansion.
  Comments and commas are ignored; skipped selections and unselected operations
  still count toward the token limit.
- 256 bytes per name and 64 levels of syntax nesting. The existing maximum field
  depth remains 20.
- 64 MiB of input expansion work, measured as request body bytes times expanded
  token cost, before the executor copies arguments into individual field calls.

Budget failures cancel sibling resolvers and log scans, and return an error
without partial data. These are operation and result-expansion limits, not an
exact process heap quota: concurrent backend loads allocate before their size can
be checked, and temporary encoder buffers also use memory.
