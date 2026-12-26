# terraform-provider-superspace

A Terraform provider for the DNS of [Superspace](https://control.superspace.nl), `alserda-nl/superspace`. It manages the DNS records of zones at Superspace, one resource per record. It calls Superspace through [go-superspace](https://github.com/alserda-nl/go-superspace) and is built on terraform-plugin-framework. The [provider's documentation](docs/index.md) says how it is configured.

## Development

```sh
make install-golangci  # installs the golangci-lint version CI runs
make lint              # runs whatever golangci-lint is on the PATH
make test              # every test, with the race detector; needs terraform
make cover             # every test, and how much of the code they cover
make docs              # docs/ from the schemas, templates/ and examples/
```

## License

MPL-2.0
