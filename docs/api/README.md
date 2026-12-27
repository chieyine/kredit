# API documentation

[`../../api/openapi.yaml`](../../api/openapi.yaml) is the canonical REST
contract. The adjacent `openapi.yaml` file is a generated mirror of the canonical spec, not an index pointer. Update the
canonical contract before API behaviour, then run the route-contract and frontend-coverage checks. Go handlers and SQL
are handwritten; see ADR 0005. Frontend consumers validate their response shapes.
