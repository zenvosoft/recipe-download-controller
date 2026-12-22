# Recipe Download Controller

Sends the approved settings for an order to the machine, reads them back and compares every value. An order can start only when the machine was seen with the right settings. Machines can be connected through a small gateway program, directly over Modbus TCP, or not at all: then the operator types the values and what the control shows.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run through its pages, forms and API with test data, plus unit tests. The Modbus TCP part was tested against a simulated controller only, not against a real PLC, and no gateway for a machine was tested. It has not been used in production: try it with your own machines, without material, first.

## Features

- **One scan at the machine.** The order number decides which recipe is sent. A wrong order, a missing recipe or a busy machine is refused with the reason, and the refusal is recorded.
- **Machine types with their parameters**: tag, unit, limits, decimals, tolerance, critical or not, and the Modbus register.
- **Recipes for a product on a machine** with numbered versions, comparison with the version before, and approval by a second person.
- **Three ways to the machine**: a gateway that fetches the values through the API, Modbus TCP, or a printed setting sheet.
- **Read back and compare.** Every critical value must be read. A difference of a critical value can never be accepted.
- **Temporary values** for one order, with reason and inside the limits. The recipe stays as it is.
- **Checks after the download**: typed, over Modbus or through the API. A changed value turns the machine red on the overview.
- **Orders** with priority, due date, start, interruption and finish.
- **CSV** import of values from a file of the control, export of recipes, downloads and orders.
- **Reports**: right the first time, median time, reasons for refusals, values that differ most, values that are changed for many orders.

## How it works

1. A process engineer adds a machine type with its parameters, the machines, the products and the recipes. Another one approves each version.
2. Orders are entered by hand or come through the API.
3. The operator scans the order at the machine. The program copies the approved values and the temporary values of this order into a download, so that later changes do not alter what was sent.
4. The values are written and read back.
5. If all values agree, the order can start. If not, the operator corrects the machine and reads again, or sends again.

## Rules

- Settings are sent only if: the order is open or running, it is planned on this machine, a version is approved, every parameter in use has a value inside its present limits, no other order is running and no other download is going on.
- If a parameter is added or a limit becomes tighter, approved versions that do not fit are not sent any more.
- A number agrees when |value read back, rounded to the decimals − set value| ≤ tolerance. Text and switches must be equal.
- An order can start only if the last download that may have reached the machine belongs to it and ended well, no later check found a difference, no temporary value was changed since, and the version is still the approved one.
- A download that failed before anything was written leaves the machine as it was. After any other failure the settings count as uncertain until a download ends well.
- A gateway has 2 minutes to fetch the values and 5 minutes to answer. Both limits can be changed.
- Whoever wrote, changed or submitted a version cannot approve it. A recipe has one open version at most.
- Right the first time = downloads whose first result was verified ÷ downloads with a first result.

## Modbus TCP

The program uses function 16 to write and function 3 to read holding registers. Register numbers are protocol addresses from 0, so 40001 in many manuals is register 0. Register = value × factor. Stored as 16 bit, 16 bit with sign, 32 bit, 32 bit with sign or 32 bit float; 32 bit values have the high word first unless you change it for the machine.

If you enter a ready register, values are written only while it holds 1. Let the controller take over new values only when that is safe, and check limits in the controller as well. Modbus TCP has no password and no encryption: keep these machines in their own network.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8037 and enter the setup code printed in the terminal. Then add two users with the role Process engineer, a machine type with its parameters, machines, products and recipes.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8037` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

Run the unit tests with `go test ./...`

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Overview | `/dashboard` | Viewer |
| Machines | `/machines` | Viewer |
| Orders | `/orders` | Viewer |
| Recipes | `/recipes` | Viewer |
| Downloads | `/downloads` | Viewer |
| Reports | `/reports` | Viewer |
| Products | `/products` | Viewer |
| Machine types | `/types` | Viewer |
| Time limits | `/settings` | Process engineer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see everything, print setting sheets, export |
| Machine operator | also send settings, type values read back, check a machine, start, interrupt and finish orders |
| Process engineer | also machine types, machines, products, recipes, orders, temporary values, accepted differences, approval of other people's versions |
| Administrator | also users, API tokens, audit trail, backup |

## API

Create a token under API tokens. A gateway needs an operator token, an ERP system that adds orders needs a process engineer token.

    TOKEN=...
    BASE=http://127.0.0.1:8037/api/v1

    # gateway: is there something to send? (ask every few seconds)
    curl -X POST $BASE/machines/EX-1/take -H "Authorization: Bearer $TOKEN"
    {"download":{"id":12,"machine":"EX-1","order":"WO-1","recipe_version":2,"values":[{"tag":"ZONE1","value":182.5,"critical":true,"tolerance":2}]}}

    # gateway: report what the machine has now, or why it did not work
    curl -X POST $BASE/downloads/12/result -H "Authorization: Bearer $TOKEN" -d '{"actuals":{"ZONE1":182.4,"VACUUM":true}}'
    curl -X POST $BASE/downloads/12/result -H "Authorization: Bearer $TOKEN" -d '{"error":"no connection to the PLC"}'

    # compare again during the order
    curl -X POST $BASE/machines/EX-1/check -H "Authorization: Bearer $TOKEN" -d '{"actuals":{"ZONE1":190}}'
    {"check":3,"compared":1,"detail":"ZONE1 is 190 instead of 182.5","different":1}

    # ask for the settings of an order without the page, for example from a scanner
    curl -X POST $BASE/machines/EX-1/request -H "Authorization: Bearer $TOKEN" -d '{"order":"WO-1"}'

    # ERP: add an order
    curl -X POST $BASE/orders -H "Authorization: Bearer $TOKEN" \
      -d '{"number":"WO-9","product":"PIPE-20","machine":"EX-1","quantity":500,"due":"2027-01-15","priority":3}'

A refusal has status 422 and an `error` text. Taking a download marks it as being sent, so two gateways cannot take the same one.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/machines/{code}` | Viewer |
| POST | `/api/v1/machines/{code}/request` | Machine operator |
| POST | `/api/v1/machines/{code}/take` | Machine operator |
| POST | `/api/v1/machines/{code}/check` | Machine operator |
| GET | `/api/v1/downloads/{id}` | Viewer |
| POST | `/api/v1/downloads/{id}/result` | Machine operator |
| POST | `/api/v1/orders` | Process engineer |
| GET | `/api/v1/orders/{number}` | Viewer |
<!-- /endpoints -->

## Limits

- This is not a safety function. Limits that protect people or the machine belong into the controller.
- Only Modbus TCP is built in. For OPC UA, Siemens S7, EtherNet/IP, Euromap 63 or 77 and others you need a gateway program that uses the API; none is included.
- The program does not watch a machine all the time. It knows what was read at a download or a check.
- Text cannot be sent over Modbus. A machine with text parameters needs the gateway or the setting sheet.
- For machines without a connection the result is what the operator types.
- One order runs on one machine, and a recipe is one flat list of values: no steps, ramps or phases, no batch control as in ISA-88.
- Order numbers are typed or scanned with a scanner that acts as a keyboard.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
