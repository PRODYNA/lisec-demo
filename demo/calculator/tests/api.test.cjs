const { test } = require("node:test");
const assert = require("node:assert/strict");
const http = require("node:http");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const path = require("node:path");

async function start(t, directory, assembly, env) {
  const socket = http.createServer();
  socket.listen(0, "127.0.0.1");
  await once(socket, "listening");
  const port = socket.address().port;
  await new Promise(resolve => socket.close(resolve));
  let output = "";
  const app = spawn("dotnet", [`${assembly}.dll`], {
    cwd: path.join(directory, "bin/Release/net11.0/publish"),
    env: { ...process.env, HTTP_PORT: String(port), ...env }
  });
  app.stdout.on("data", data => output += data);
  app.stderr.on("data", data => output += data);
  t.after(() => app.kill());
  const base = `http://127.0.0.1:${port}`;
  for (let i = 0; i < 100; i++) {
    try {
      if ((await fetch(base + "/health")).ok) return base;
    } catch {}
    await new Promise(resolve => setTimeout(resolve, 50));
  }
  assert.fail(`Service did not start: ${output}`);
}

test("schema-first API composes source backends and calculates current prices", async t => {
  assert.ok(process.env.DATABASE_URL, "Set DATABASE_URL to a dedicated empty test database.");
  let products = [
    { id: "one", productId: "A", name: "<script>test</script>" },
    { id: "two", productId: "A", name: "Shared price" },
    { id: "free", productId: "B", name: "Free" },
    { id: "missing", productId: "a", name: "Case-sensitive missing price" },
    { id: "undefined", productId: "C", name: "Undefined" }
  ];
  let prices = [
    { productnumber: "A", price: 0.1, defined: true },
    { productnumber: "B", price: 0, defined: true },
    { productnumber: "C", price: 9, defined: false }
  ];
  let failure = null;
  const calls = [];
  const source = http.createServer(async (req, res) => {
    calls.push(req.url);
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const request = JSON.parse(Buffer.concat(chunks));
    assert.equal(req.method, "POST");
    res.setHeader("Content-Type", "application/json");
    if (failure === req.url) {
      res.end(JSON.stringify({ errors: [{ message: "offline" }] }));
    } else if (req.url === "/product/api/graphql") {
      assert.equal(request.query, "{products{id productId name}}");
      res.end(JSON.stringify({ data: { products } }));
    } else {
      assert.equal(req.url, "/pricing/api/graphql");
      assert.equal(request.query, "{prices{productnumber price defined}}");
      res.end(JSON.stringify({ data: { prices } }));
    }
  });
  source.listen(0, "127.0.0.1");
  await once(source, "listening");
  t.after(() => source.close());
  const upstream = `http://127.0.0.1:${source.address().port}`;
  const backend = await start(t, path.join(__dirname, ".."), "Calculator", {
    MAIN_PATH: "/calculator/api",
    PRODUCT_API_URL: upstream + "/product/api/graphql",
    PRICING_API_URL: upstream + "/pricing/api/graphql"
  });
  async function query(query, variables) {
    const response = await fetch(backend + "/calculator/api/graphql", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ query, variables })
    });
    return response.json();
  }
  let result = await query("{products{id productId name price}}");
  assert.equal(result.errors, undefined, JSON.stringify(result));
  assert.deepEqual(result.data.products.map(product => product.price), [0.1, 0.1, 0, null, null]);
  assert.equal(calls.length, 2);
  const operation = "query($items:[CalculationItemInput!]!){calculate(items:$items){lines{product{id price} amount lineTotal} total}}";
  async function calculate(items) { return query(operation, { items }); }
  result = await calculate([{ productId: "one", amount: 3 }, { productId: "two", amount: 2 }, { productId: "free", amount: 4 }]);
  assert.equal(result.errors, undefined, JSON.stringify(result));
  assert.equal(result.data.calculate.total, 0.5);
  assert.deepEqual(result.data.calculate.lines.map(line => line.lineTotal), [0.3, 0.2, 0]);
  prices[0].price = 0.2;
  result = await calculate([{ productId: "one", amount: 3 }]);
  assert.equal(result.data.calculate.total, 0.6, "must reload current prices");
  const snapshotResult = await query("query{calculate(items:[{productId:\"one\",amount:3}]){snapshot total}}");
  const snapshot = snapshotResult.data.calculate.snapshot;
  prices[0].price = 99;
  const saveOperation = "mutation($snapshot:String!){saveCalculation(snapshot:$snapshot){id created calculation{total lines{product{name price} amount lineTotal}}}}";
  const savedResult = await query(saveOperation, { snapshot });
  assert.equal(savedResult.errors, undefined, JSON.stringify(savedResult));
  const saved = savedResult.data.saveCalculation;
  assert.equal(saved.calculation.total, 0.6);
  assert.equal(saved.calculation.lines[0].product.price, 0.2);
  assert.equal((await query(saveOperation, { snapshot })).data.saveCalculation.id, saved.id);
  assert.equal((await query(saveOperation, { snapshot: "tampered" })).errors[0].extensions.code, "INVALID_SNAPSHOT");
  failure = "/product/api/graphql";
  let history = await query("{savedCalculations{id calculation{total}}}");
  assert.equal(history.errors, undefined);
  assert.ok(history.data.savedCalculations.some(entry => entry.id === saved.id && entry.calculation.total === 0.6));
  failure = null;
  assert.equal((await query("mutation($id:ID!){deleteCalculation(id:$id)}", { id: saved.id })).data.deleteCalculation, true);
  assert.equal((await query("mutation($id:ID!){deleteCalculation(id:$id)}", { id: saved.id })).data.deleteCalculation, false);
  prices[0].price = 0.2;
  assert.equal((await calculate([])).data.calculate.total, 0);
  for (const [items, code] of [
    [[{ productId: "one", amount: -1 }], "INVALID_ITEMS"],
    [[{ productId: "one", amount: 1 }, { productId: "one", amount: 2 }], "INVALID_ITEMS"],
    [[{ productId: "missing", amount: 1 }], "PRICE_UNDEFINED"],
    [[{ productId: "undefined", amount: 0 }], "PRICE_UNDEFINED"],
    [[{ productId: "unknown", amount: 1 }], "PRODUCT_UNAVAILABLE"]
  ]) {
    result = await calculate(items);
    assert.equal(result.errors[0].extensions.code, code, JSON.stringify(result));
    assert.equal(result.data, null);
  }
  assert.ok((await calculate([{ productId: "one", amount: 1.5 }])).errors);
  assert.ok((await calculate([{ productId: "one", amount: 2147483648 }])).errors);
  prices[0].price = 1e28;
  result = await calculate([{ productId: "one", amount: 10 }]);
  assert.equal(result.errors[0].extensions.code, "CALCULATION_OVERFLOW");
  prices[0].price = 1e30;
  result = await query("{products{id}}");
  assert.equal(result.errors[0].extensions.code, "SOURCE_UNAVAILABLE");
  prices[0].price = 0.1;
  for (const endpoint of ["/product/api/graphql", "/pricing/api/graphql"]) {
    failure = endpoint;
    result = await query("{products{id}}");
    assert.equal(result.errors[0].extensions.code, "SOURCE_UNAVAILABLE");
  }
  failure = null;
  result = await query("{__schema{queryType{name} mutationType{name}} __type(name:\"CalculationItemInput\"){inputFields{name type{kind name ofType{name}}}}}");
  assert.equal(result.errors, undefined);
  assert.equal(result.data.__schema.queryType.name, "Query");
  assert.equal(result.data.__schema.mutationType.name, "Mutation");
  assert.deepEqual(result.data.__type.inputFields.map(field => field.name), ["productId", "amount"]);
  const playground = await fetch(backend + "/calculator/api/graphql", { headers: { Accept: "text/html" } });
  assert.equal(playground.status, 200);
  assert.match(await playground.text(), /nitro/i);

  const frontend = await start(t, path.join(__dirname, "../../calculator-frontend"), "CalculatorFrontend", {
    MAIN_PATH: "/calculator", CALCULATOR_API_URL: backend + "/calculator/api/graphql"
  });
  const response = await fetch(frontend + "/calculator/");
  assert.equal(response.status, 200);
  assert.match(response.headers.get("cache-control"), /\bno-store\b/);
  const html = await response.text();
  assert.match(html, /<base href="http:\/\/127.0.0.1:\d+\/calculator\/"/);
  assert.match(html, /_framework\/blazor.web.js/);
  const script = await fetch(frontend + "/calculator/_framework/blazor.web.js");
  assert.equal(script.status, 200);
  assert.match(script.headers.get("content-type"), /javascript/);
  const negotiate = await fetch(frontend + "/calculator/_blazor/negotiate?negotiateVersion=1", { method: "POST" });
  assert.equal(negotiate.status, 200);
  assert.ok((await negotiate.json()).availableTransports.some(transport => transport.transport === "WebSockets"));
});
