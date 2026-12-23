# Kelon

Kelon is a policy enforcement point, that is wrapping the [Open Policy Agent](https://www.openpolicyagent.org) (OPA) and adding more functionality in terms of microservices.

### Status
[![codecov](https://codecov.io/gh/unbasical/kelon/branch/main/graph/badge.svg)](https://codecov.io/gh/unbasical/kelon)
[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Funbasical%2Fkelon.svg?type=shield)](https://app.fossa.com/projects/git%2Bgithub.com%2Funbasical%2Fkelon?ref=badge_shield)

## Problems you face when applying authorizing to your services

Let's say you have some services you would like to have authorization implemented into. With this challenge in mind there are basically two options:

1. Use code to secure your endpoints 
    * In case of REST-Services nearly every framework provides something like Guards or so
2. Use tools to secure your endpoints 
    * Just add some small code snippets to your service (like Request-Interceptors) and let a tool handle the decision for you

It's obvious that the second option not only increases the speed at which you'll implement your service (**focusing only on the functionality**), but also grants much more
security because **all** your **policies** are **stored and enforced in one place** (they can also be separately tested).

This is basically the problem that the Open Policy Agent solves. The only problem is that it is very hard to integrate
the OPA into a project because it needs the data which is needed to enforce policies to be stored inside it. This leads to work flows where
you copy an abstraction of your entire database into OPA which is not only redundant, but also leads to synchronization issues.

## How Kelon solves authorization

Kelon is basically a proxy of OPA's Data-API which is connected to all your data sources and responds to incoming queries with "ALLOW" or "DENY".
This request contains all information about i.e. the incoming client request to your service.
Internally, Kelon uses the provided input to determine a [OPA-Package](https://www.openpolicyagent.org/docs/latest/policy-language/#packages) which it then sends a query to (using OPA's [Partial Evaluation](https://www.openpolicyagent.org/docs/latest/rest-api/#compile-api)).
The result of this query is interpreted and (in case of any "unknowns") translated into a data source query which will be used to make the decision.

## Getting Started

To show you the capabilities of Kelon in action, we provided a simple [example setup of Kelon](./examples/docker-compose) with three databases [My-SQL, PostgreSQL, Mongo-DB].
In order to run this example you need to install [Docker](https://docs.docker.com/install/) and [Docker-Compose](https://docs.docker.com/compose/install/) and [Postman (optional)](https://www.postman.com/downloads/).
Afterwards you can run the example like this:

```bash
$ git clone git@github.com:unbasical/kelon.git
$ cd kelon
$ docker-compose up -d
```

After everything is up and running, you can use this [Postman-Collection](./examples/kelon_example_E2E.postman_collection.json) to verify that kelon is working correctly.

## Servers

Kelon serves the endpoints which decide on requests separately from the endpoints which manage it.
Each server listens on a host and a port. An empty host, the default, listens on all interfaces.

| Server            | Endpoints                                                                                                                | Enabled by                                   | Host / port flags (env), default port                                                         |
|-------------------|--------------------------------------------------------------------------------------------------------------------------|----------------------------------------------|-----------------------------------------------------------------------------------------------|
| HTTP ingress      | OPA's Data-API: `GET`/`POST <path-prefix>/data`                                                                          | `--ingress-http-enabled` (default `true`)    | `--ingress-http-host` / `--ingress-http-port` (`INGRESS_HTTP_HOST` / `INGRESS_HTTP_PORT`), `8181`   |
| Envoy ingress     | Envoy's [ext_authz](https://www.envoyproxy.io/docs/envoy/latest/api-v3/service/auth/v3/external_auth.proto) gRPC API     | `--ingress-envoy-enabled` (default `false`)  | `--ingress-envoy-host` / `--ingress-envoy-port` (`INGRESS_ENVOY_HOST` / `INGRESS_ENVOY_PORT`), `9191` |
| Management server | `/health`, `/metrics`, OPA's Policy-API `<path-prefix>/policies` and `PUT`/`PATCH`/`DELETE <path-prefix>/data/<path>`    | always                                       | `--management-host` / `--management-port` (`MANAGEMENT_HOST` / `MANAGEMENT_PORT`), `8182`           |

At least one ingress must be enabled, i.e. `--no-ingress-http-enabled --ingress-envoy-enabled` (or `INGRESS_HTTP_ENABLED=false INGRESS_ENVOY_ENABLED=true`) runs kelon with the Envoy ingress only.
Run `kelon --help` for all flags.


# Want to know more about Kelon?

Then visit our [official docs](https://docs.kelon.io/).

## License

[![FOSSA Status](https://app.fossa.com/api/projects/git%2Bgithub.com%2Funbasical%2Fkelon.svg?type=large)](https://app.fossa.com/projects/git%2Bgithub.com%2Funbasical%2Fkelon?ref=badge_large)