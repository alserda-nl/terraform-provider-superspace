# terraform-provider-superspace

A Terraform provider for the DNS of [Superspace](https://control.superspace.nl), `alserda-nl/superspace`. It manages the DNS records of zones at Superspace, one resource per record. It calls Superspace through [go-superspace](https://github.com/alserda-nl/go-superspace) and is built on terraform-plugin-framework.

## What it offers

- The data source `superspace_dns_zone` reads a zone that exists, by its name.
- The resource `superspace_dns_record` creates, changes, deletes and imports one DNS record.

It does not create or delete zones, and it does not manage DNSSEC.

The [documentation](docs/) describes every argument and attribute. It is tested with Terraform 1.10 and with the latest version.

## Example

```terraform
terraform {
  required_providers {
    superspace = {
      source = "alserda-nl/superspace"
    }
  }
}

# The key is read from SUPERSPACE_API_KEY.
provider "superspace" {}

resource "superspace_dns_record" "www" {
  zone  = "example.com"
  name  = "www"
  type  = "A"
  value = "192.0.2.1"
}
```

## The API key

An API key is made in Superspace's dashboard, under the user's API keys. It reaches every zone its user reaches: there is no key for one zone, and no read-only key. Give it in the environment variable `SUPERSPACE_API_KEY`, or as `api_key` from a variable that is `sensitive` and `ephemeral`, so that neither the configuration nor a saved plan file holds it.

## Superspace's request limit

Superspace limits how many requests it takes in a period, and answers 429 above that. The provider then waits and tries again; the [provider's page](docs/index.md) says for how long. A plan or apply that seems to hang may be waiting: with `TF_LOG_PROVIDER=WARN` set, each wait shows as a line with its length.

## Development

```sh
make install-golangci  # installs the golangci-lint version CI runs
make lint              # runs whatever golangci-lint is on the PATH
make test              # every test, with the race detector; needs terraform
make cover             # every test, and how much of the code they cover
make docs              # docs/ from the schemas, templates/ and examples/
```

`internal/provider` is the provider with its unit tests; `testacc` runs Terraform against a fake of Superspace's API, which is go-superspace's `fakesuperspace` package; `docs/` is generated, so change the schemas, `templates/` or `examples/` instead.

`make test` and `make cover` run against a fake of Superspace's API that the tests start themselves. They need no API key and send nothing to Superspace.

## The tests in a zone of your own

The acceptance tests can also run against Superspace, in a zone you keep for tests. The zone needs a TXT record named `_superspace-test-zone` whose value is the zone's own name; without it no test runs.

```sh
export SUPERSPACE_API_KEY=...            # a key that reaches the zone
export SUPERSPACE_TEST_ZONE=example.com  # your zone
make test-zone
```

The tests create, change and delete records of the types the resource manages. Every record they create holds the run's label, `t-` and six hex digits, in its name or its value. Tests that need the fake are skipped.

All requests go through a guard in the tests' own process, which refuses, before anything is sent, a request for another zone, a create without the label, and a change or a delete of a record the run did not create. The run fails when the guard refused a request, or when the zone afterwards does not hold the records it held before.

A run makes several hundred requests, about what Superspace takes from one address in ten minutes. It can therefore sit in a wait, and it leaves little for other runs from that address meanwhile.

A run that is stopped halfway can leave records behind, and the next run refuses to start while the zone holds a label. Delete those records by hand.

## License

MPL-2.0
