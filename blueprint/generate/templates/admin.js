import { createClient, resources } from "./forest.js";

const element = id => document.getElementById(id);
const token = element("token");
const model = element("model");
const key = element("key");
const input = element("input");
const status = element("status");
const client = createClient({ token: () => token.value.trim() });
const size = 20;
let offset = 0;

for (const name of Object.keys(resources)) model.add(new Option(name, name));
if (!model.value) {
  status.textContent = "No models have a read policy. Review the blueprint before rebuilding.";
  element("load").disabled = true;
}

function reset() {
  element("dataset").hidden = true;
  element("rows").replaceChildren();
  element("result").textContent = "";
  input.value = "{}";
  key.value = "";
  offset = 0;
  status.textContent = "";
}
model.onchange = token.oninput = reset;
element("clear").onclick = () => { token.value = ""; reset(); };
key.oninput = () => { input.value = "{}"; element("result").textContent = ""; };

function on(id, action) {
  element(id).onclick = async () => {
    const controls = element("controls");
    controls.disabled = true;
    status.textContent = "Loading…";
    try {
      status.textContent = await action() || "";
    } catch (error) {
      status.textContent = error.message;
    } finally {
      controls.disabled = false;
    }
  };
}

function cell(row, text, type = "td") {
  const el = document.createElement(type);
  el.textContent = text;
  row.append(el);
  return el;
}

async function load(start = 0) {
  const spec = resources[model.value];
  const page = await client[model.value].list({ offset: start, limit: size });
  reset();
  offset = start;
  const header = document.createElement("tr");
  if (spec.keys.length) cell(header, "Record", "th");
  for (const col of spec.fields) cell(header, col, "th");
  element("columns").replaceChildren(header);
  for (const record of page.items) {
    const row = document.createElement("tr");
    if (spec.keys.length) {
      const button = document.createElement("button");
      button.textContent = "Select";
      button.className = "quiet";
      button.onclick = () => {
        key.value = spec.keys.map(k => record[k]).join(",");
        element("result").textContent = "";
        input.value = JSON.stringify(Object.fromEntries(spec.writable.filter(k => Object.hasOwn(record, k)).map(k => [k, record[k]])), null, 2);
        key.focus();
      };
      cell(row, "").append(button);
    }
    for (const col of spec.fields) {
      const value = record[col];
      cell(row, typeof value === "string" ? value : JSON.stringify(value));
    }
    element("rows").append(row);
  }
  element("back").disabled = offset === 0;
  element("next").disabled = !page.has_more;
  element("page").textContent = "Page " + (1 + offset / size);
  const relations = Object.keys(spec.relations);
  element("relation").replaceChildren(...relations.map(rel => new Option(rel, rel)));
  element("related").hidden = !relations.length;
  element("changes").hidden = !spec.writable.length;
  element("editor").hidden = !relations.length && !spec.writable.length;
  element("create").hidden = !spec.canCreate;
  element("hint").textContent = "Writable fields include " + spec.writable.join(", ") + ". Server permissions apply.";
  element("dataset").hidden = false;
  return page.items.length + " rows on this page.";
}

on("load", () => load());
on("back", () => load(offset - size));
on("next", () => load(offset + size));
on("follow", async () => {
  if (!key.value) throw new Error("Select a record first.");
  const rel = element("relation").value;
  const result = await client[model.value].relations[rel](key.value);
  element("result").textContent = JSON.stringify(result, null, 2);
});
for (const [id, action] of [["create", "create"], ["update", "update"], ["remove", "delete"]]) {
  on(id, async () => {
    const resource = client[model.value];
    if (id !== "create" && !key.value) throw new Error("Select a record first.");
    const record = id === "create" ? "a new record" : "record " + key.value;
    if (!confirm(action + " " + record + " in " + model.value + "?")) return "Cancelled.";
    if (id === "remove") await resource.delete(key.value);
    else if (id === "update") await resource.update(key.value, JSON.parse(input.value));
    else await resource.create(JSON.parse(input.value));
    return "Change saved. " + await load(offset);
  });
}
