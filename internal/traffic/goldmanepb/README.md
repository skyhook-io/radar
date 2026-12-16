# goldmanepb

The gRPC API of Calico Goldmane, the flow aggregator Radar reads Live Traffic
from on Calico clusters.

Copied from Calico `v3.30.4`, `goldmane/proto` (`api.proto` plus the generated
`api.pb.go` and `api_grpc.pb.go`), Apache-2.0. The only changes are the Go
package name (`proto` to `goldmanepb`) and the license header at the top of
each file. Calico is a single Go module, so importing the package directly
would pull in the whole Calico repository.

Radar calls only `Flows.List` and sends no filter. Up to Calico 3.33 the API
changed only in policy filter fields, so this copy reads those Goldmane
versions too.

To refresh from another Calico tag:

```sh
scripts/update-goldmane-proto.sh v3.30.4
```
