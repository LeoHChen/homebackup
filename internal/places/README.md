# Built-in place data

Two files in this folder are data, not code. They are built into the
server so that it can name places and draw a map without asking any other
computer.

| File | Content | Source | Licence |
|---|---|---|---|
| `places.tsv.gz` | Names, coordinates, country, region, and population of about 227,000 towns and cities (GeoNames `cities500`), with the names of countries and first-level regions | [GeoNames](https://www.geonames.org/) | [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/) |
| `world.json.gz` | Outlines of countries, state and province borders, and lakes at 1:50 million, in steps of a hundredth of a degree | [Natural Earth](https://www.naturalearthdata.com/) | Public domain |

To rebuild them (for newer data), download the files listed at the top of
`gen/main.go` into a folder and run, in this folder:

```sh
go run gen/main.go <folder>
```

The country outlines show borders as Natural Earth draws them, which is
its view of who controls what; they are a backdrop for photos, not a
statement.
