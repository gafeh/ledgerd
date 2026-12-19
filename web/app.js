"use strict";

const state = { accounts: [], byId: new Map(), scales: new Map() };

const $ = (id) => document.getElementById(id);

async function call(method, path, body, headers = {}) {
  const init = { method, headers: { ...headers } };
  if (body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const res = await fetch(path, init);
  const text = await res.text();
  let parsed = null;
  if (text) {
    try { parsed = JSON.parse(text); } catch { parsed = text; }
  }
  return { status: res.status, replayed: res.headers.get("Idempotency-Replayed") === "true", body: parsed };
}

function amountCell(amount) {
  const negative = amount.amount.startsWith("-");
  const td = document.createElement("td");
  td.className = negative ? "num credit" : "num";
  td.innerHTML = `${amount.amount}<span class="currency">${amount.currency}</span>`;
  return td;
}

function describeAccount(id) {
  const account = state.byId.get(id);
  return account ? account.name : id.slice(0, 8);
}

function relativeTime(iso) {
  const seconds = Math.round((Date.now() - new Date(iso).getTime()) / 1000);
  if (seconds < 60) return `${seconds}s ago`;
  if (seconds < 3600) return `${Math.round(seconds / 60)}m ago`;
  if (seconds < 86400) return `${Math.round(seconds / 3600)}h ago`;
  return new Date(iso).toLocaleDateString();
}

async function loadCurrencies() {
  const { body } = await call("GET", "/v1/currencies");
  for (const c of (body && body.currencies) || []) {
    state.scales.set(c.code, c.scale);
  }
}

async function loadAccounts() {
  const { body } = await call("GET", "/v1/accounts");
  state.accounts = (body && body.accounts) || [];
  state.byId = new Map(state.accounts.map((b) => [b.account.id, b.account]));

  const tbody = $("accounts-body");
  tbody.innerHTML = "";
  if (state.accounts.length === 0) {
    tbody.innerHTML = '<tr><td colspan="3" class="empty">no accounts yet, run the seeder</td></tr>';
  }
  for (const b of state.accounts) {
    const tr = document.createElement("tr");
    const name = document.createElement("td");
    name.className = "account-name";
    name.textContent = b.account.name;
    const cls = document.createElement("td");
    cls.className = "class";
    cls.textContent = b.account.type;
    tr.append(name, cls, amountCell(b.balance));
    tbody.append(tr);
  }

  for (const selectId of ["from", "to"]) {
    const select = $(selectId);
    const previous = select.value;
    select.innerHTML = "";
    for (const b of state.accounts) {
      const option = document.createElement("option");
      option.value = b.account.id;
      option.textContent = `${b.account.name}  ${b.balance.amount} ${b.balance.currency}`;
      select.append(option);
    }
    if (previous) select.value = previous;
  }
  const usd = state.accounts.filter((b) => b.account.currency === "USD");
  if (usd.length >= 2 && !$("from").value) {
    $("from").value = usd[0].account.id;
    $("to").value = usd[1].account.id;
  }
}

async function loadJournal() {
  const { body } = await call("GET", "/v1/transactions?limit=25");
  const rows = (body && body.transactions) || [];
  const tbody = $("journal-body");
  tbody.innerHTML = "";
  if (rows.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="empty">no entries yet</td></tr>';
    return;
  }
  for (const tx of rows) {
    const tr = document.createElement("tr");

    const ref = document.createElement("td");
    ref.textContent = tx.reference || "\u2014";

    const narration = document.createElement("td");
    narration.textContent = tx.narration || "\u2014";

    const legs = document.createElement("td");
    const wrap = document.createElement("div");
    wrap.className = "legs";
    for (const p of tx.postings || []) {
      const leg = document.createElement("div");
      leg.className = "leg";
      const negative = p.amount.amount.startsWith("-");
      leg.innerHTML =
        `<span>${describeAccount(p.account_id)}</span>` +
        `<span class="${negative ? "credit" : ""}">${p.amount.amount} ${p.amount.currency}</span>`;
      wrap.append(leg);
    }
    legs.append(wrap);

    const when = document.createElement("td");
    when.className = "num";
    when.textContent = relativeTime(tx.created_at);

    tr.append(ref, narration, legs, when);
    tbody.append(tr);
  }
}

async function loadTrialBalance() {
  const { body } = await call("GET", "/v1/trial-balance");
  const tbody = $("trial-body");
  tbody.innerHTML = "";
  const rows = (body && body.rows) || [];
  if (rows.length === 0) {
    tbody.innerHTML = '<tr><td colspan="4" class="empty">nothing to total</td></tr>';
    return;
  }
  let currency = null;
  for (const row of rows) {
    if (row.currency !== currency) {
      currency = row.currency;
      const head = document.createElement("tr");
      const cell = document.createElement("td");
      cell.colSpan = 4;
      cell.className = "class";
      cell.textContent = currency;
      head.append(cell);
      tbody.append(head);
    }
    const tr = document.createElement("tr");
    const cls = document.createElement("td");
    cls.className = "class";
    cls.textContent = row.type;
    tr.append(cls, amountCell(row.debits), amountCell(row.credits), amountCell(row.net));
    tbody.append(tr);
  }
  for (const total of (body && body.totals) || []) {
    const tr = document.createElement("tr");
    const label = document.createElement("td");
    label.className = "class";
    label.textContent = `${total.currency} total`;
    tr.append(label, document.createElement("td"), document.createElement("td"), amountCell(total.total));
    tbody.append(tr);
  }
}

async function loadReconciliation() {
  const verdict = $("verdict");
  verdict.textContent = "checking";
  verdict.dataset.state = "pending";

  const { body } = await call("GET", "/v1/reconciliation");
  if (!body || typeof body !== "object") {
    verdict.textContent = "unavailable";
    verdict.dataset.state = "broken";
    return;
  }

  verdict.textContent = body.balanced ? "the books balance" : "out of balance";
  verdict.dataset.state = body.balanced ? "balanced" : "broken";
  $("verdict-detail").textContent =
    `${body.posting_count} postings checked in ${body.took_ms} ms`;

  const stats = $("recon-stats");
  stats.innerHTML = "";
  const figures = [
    ["Accounts", body.account_count],
    ["Transactions", body.transaction_count],
    ["Postings", body.posting_count],
    ["Drifted accounts", (body.balance_drift || []).length],
    ["Unbalanced", (body.unbalanced_transactions || []).length],
    ["Took", `${body.took_ms} ms`],
  ];
  for (const [label, value] of figures) {
    const dt = document.createElement("dt");
    dt.textContent = label;
    const dd = document.createElement("dd");
    dd.textContent = value;
    stats.append(dt, dd);
  }

  const detail = $("recon-detail");
  detail.innerHTML = "";
  const residuals = body.residuals || [];
  if (residuals.length > 0) {
    const head = document.createElement("div");
    head.className = "result-head";
    head.textContent = "Residual per currency";
    const pre = document.createElement("pre");
    pre.textContent = residuals.map((r) => `${r.currency}  ${r.total.amount}`).join("\n");
    detail.append(head, pre);
  }
  if ((body.balance_drift || []).length > 0) {
    const pre = document.createElement("pre");
    pre.textContent = JSON.stringify(body.balance_drift, null, 2);
    detail.append(pre);
  }
}

function showResult(target, label, outcome) {
  target.hidden = false;
  target.dataset.state = outcome.status < 400 ? "ok" : "error";
  target.innerHTML = "";
  const head = document.createElement("div");
  head.className = "result-head";
  head.textContent = `${label} \u2014 HTTP ${outcome.status}${outcome.replayed ? " \u2014 Idempotency-Replayed: true" : ""}`;
  const pre = document.createElement("pre");
  pre.textContent = JSON.stringify(outcome.body, null, 2);
  target.append(head, pre);
}

function scaleOf(currency) {
  const scale = state.scales.get(currency);
  return typeof scale === "number" ? scale : 2;
}

function readTransferForm() {
  const from = $("from").value;
  const account = state.byId.get(from);
  return {
    from,
    to: $("to").value,
    amount: $("amount").value.trim(),
    fee: $("fee").value.trim() || "0",
    currency: account ? account.currency : "USD",
    narration: $("narration").value,
    reference: `con-${Date.now().toString(36)}`,
  };
}

function feeAccountId(currency) {
  const revenue = state.accounts.find(
    (b) => b.account.type === "revenue" && b.account.currency === currency
  );
  return revenue ? revenue.account.id : "";
}

function buildPayload(form) {
  const fee = Number(form.fee);
  if (!Number.isFinite(fee) || fee === 0) {
    return {
      path: "/v1/transfers",
      body: {
        from_account_id: form.from,
        to_account_id: form.to,
        amount: { amount: form.amount, currency: form.currency },
        reference: form.reference,
        narration: form.narration,
      },
    };
  }

  const scale = scaleOf(form.currency);
  const gross = Number(form.amount);
  const total = (gross + fee).toFixed(scale);
  return {
    path: "/v1/transactions",
    body: {
      reference: form.reference,
      narration: form.narration,
      postings: [
        { account_id: form.from, amount: { amount: `-${total}`, currency: form.currency } },
        { account_id: form.to, amount: { amount: gross.toFixed(scale), currency: form.currency } },
        { account_id: feeAccountId(form.currency), amount: { amount: `-${fee.toFixed(scale)}`, currency: form.currency } },
      ],
    },
  };
}

async function postTransfer(times) {
  const form = readTransferForm();
  const { path, body } = buildPayload(form);

  if (path === "/v1/transactions" && !body.postings[2].account_id) {
    showResult($("transfer-result"), "Cannot charge a fee", {
      status: 400,
      body: { detail: `no revenue account exists in ${form.currency}` },
    });
    return;
  }

  const key = $("idem").value.trim() || (times > 1 ? `console-${Date.now()}` : "");
  const headers = key ? { "Idempotency-Key": key } : {};

  const outcomes = [];
  for (let i = 0; i < times; i++) {
    outcomes.push(await call("POST", path, body, headers));
  }

  const target = $("transfer-result");
  target.hidden = false;
  target.dataset.state = outcomes.every((o) => o.status < 400) ? "ok" : "error";
  target.innerHTML = "";
  outcomes.forEach((outcome, i) => {
    const head = document.createElement("div");
    head.className = "result-head";
    head.textContent =
      `Attempt ${i + 1} of ${times} \u2014 POST ${path} \u2014 HTTP ${outcome.status}` +
      (outcome.replayed ? " \u2014 replayed" : "");
    const pre = document.createElement("pre");
    pre.textContent = JSON.stringify(outcome.body, null, 2);
    target.append(head, pre);
  });

  await refresh();
}

const proofs = [
  {
    title: "A transaction that does not balance is refused",
    expect: "expect 422",
    run: async () => {
      const usd = state.accounts.filter((b) => b.account.currency === "USD");
      return call("POST", "/v1/transactions", {
        reference: `proof-unbalanced-${Date.now()}`,
        narration: "one cent short",
        postings: [
          { account_id: usd[0].account.id, amount: { amount: "100.00", currency: "USD" } },
          { account_id: usd[1].account.id, amount: { amount: "-99.99", currency: "USD" } },
        ],
      });
    },
  },
  {
    title: "An amount too precise for its currency is refused",
    expect: "expect 400",
    run: async () => {
      const usd = state.accounts.filter((b) => b.account.currency === "USD");
      return call("POST", "/v1/transfers", {
        from_account_id: usd[0].account.id,
        to_account_id: usd[1].account.id,
        amount: { amount: "1.005", currency: "USD" },
        reference: `proof-precision-${Date.now()}`,
      });
    },
  },
  {
    title: "Currencies cannot be netted against each other",
    expect: "expect 422",
    run: async () => {
      const usd = state.accounts.find((b) => b.account.currency === "USD");
      const other = state.accounts.find((b) => b.account.currency !== "USD");
      if (!other) return { status: 0, body: { detail: "seed a second currency to run this proof" } };
      const scale = scaleOf(other.account.currency);
      return call("POST", "/v1/transactions", {
        reference: `proof-fx-${Date.now()}`,
        narration: "invented exchange rate",
        postings: [
          { account_id: usd.account.id, amount: { amount: "100.00", currency: "USD" } },
          { account_id: other.account.id, amount: { amount: `-${(100).toFixed(scale)}`, currency: other.account.currency } },
        ],
      });
    },
  },
  {
    title: "An account cannot be overdrawn",
    expect: "expect 409",
    run: async () => {
      const usd = state.accounts.filter((b) => b.account.type === "asset" && b.account.currency === "USD");
      return call("POST", "/v1/transfers", {
        from_account_id: usd[0].account.id,
        to_account_id: usd[1].account.id,
        amount: { amount: "1000000.00", currency: "USD" },
        reference: `proof-overdraw-${Date.now()}`,
      });
    },
  },
  {
    title: "A misspelled field is an error, not a shrug",
    expect: "expect 400",
    run: async () => {
      const usd = state.accounts.filter((b) => b.account.currency === "USD");
      return call("POST", "/v1/transfers", {
        from_account_id: usd[0].account.id,
        to_account_id: usd[1].account.id,
        ammount: { amount: "1.00", currency: "USD" },
      });
    },
  },
  {
    title: "The same idempotency key posts once",
    expect: "expect 201 then 200",
    run: async () => {
      const usd = state.accounts.filter((b) => b.account.type === "asset" && b.account.currency === "USD");
      const key = `proof-idem-${Date.now()}`;
      const payload = {
        from_account_id: usd[0].account.id,
        to_account_id: usd[1].account.id,
        amount: { amount: "1.00", currency: "USD" },
        reference: key,
        narration: "retry proof",
      };
      const first = await call("POST", "/v1/transfers", payload, { "Idempotency-Key": key });
      const second = await call("POST", "/v1/transfers", payload, { "Idempotency-Key": key });
      return {
        status: second.status,
        replayed: second.replayed,
        body: {
          first: { status: first.status, transaction_id: first.body && first.body.id },
          second: { status: second.status, transaction_id: second.body && second.body.id, replayed: second.replayed },
          same_transaction: Boolean(first.body && second.body && first.body.id === second.body.id),
        },
      };
    },
  },
];

function renderProofs() {
  const list = $("proofs");
  list.innerHTML = "";
  for (const proof of proofs) {
    const li = document.createElement("li");
    li.className = "proof";

    const head = document.createElement("div");
    head.className = "proof-head";
    const title = document.createElement("span");
    title.className = "proof-title";
    title.textContent = proof.title;
    const expect = document.createElement("span");
    expect.className = "proof-expect";
    expect.textContent = proof.expect;
    head.append(title, expect);

    const out = document.createElement("div");
    out.className = "result proof-out";
    out.hidden = true;

    const actions = document.createElement("div");
    actions.className = "actions";
    const button = document.createElement("button");
    button.type = "button";
    button.textContent = "Run it";
    button.addEventListener("click", async () => {
      button.disabled = true;
      button.textContent = "running";
      try {
        if (state.accounts.length < 2) {
          showResult(out, "Not enough accounts", { status: 0, body: { detail: "run the seeder first" } });
          return;
        }
        showResult(out, proof.title, await proof.run());
        await refresh();
      } finally {
        button.disabled = false;
        button.textContent = "Run again";
      }
    });
    actions.append(button);

    li.append(head, actions, out);
    list.append(li);
  }
}

async function refresh() {
  await loadAccounts();
  await Promise.all([loadJournal(), loadTrialBalance(), loadReconciliation()]);
}

$("transfer-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  $("submit-once").disabled = true;
  try {
    await postTransfer(1);
  } finally {
    $("submit-once").disabled = false;
  }
});

$("submit-twice").addEventListener("click", async () => {
  $("submit-twice").disabled = true;
  try {
    await postTransfer(2);
  } finally {
    $("submit-twice").disabled = false;
  }
});

$("recheck").addEventListener("click", loadReconciliation);

renderProofs();
loadCurrencies().then(refresh);