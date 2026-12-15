import { TEST_DATA_ROOT, onCleanup } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { RoomManager } from "../src/rooms/manager.js";
import { buildBot } from "../src/engine/archetypes.js";

async function makeRoom(name) {
  const store = new Store(path.join(TEST_DATA_ROOT, "data", `${name}.db`));
  const events = new EventBus(store);
  const manager = new RoomManager({
    store,
    events,
    engine: null,
    hooks: null,
    skills: null,
    archetypes: { buildBot },
  });
  onCleanup(() => {
    manager.dispose();
    store.close();
  });
  const created = await manager.create({
    title: "room file tools",
    members: ["boss", "coder", "writer", "analyst", "reviewer", "explore", "librarian"],
    include_roles: true,
  });
  return manager.get(created.room_id);
}

function roomToolNames(room, botId) {
  return room.runnerFor(botId).customTools.map((tool) => tool.name);
}

test("archetypes that declare room_file_save can actually save room files", async () => {
  const room = await makeRoom("room-file-save-by-archetype");

  for (const botId of ["coder", "writer", "analyst", "librarian"]) {
    const names = roomToolNames(room, botId);
    assert.ok(names.includes("room_file_save"), `${botId} must be able to save room files`);
  }

  const coderSave = room.runnerFor("coder").customTools.find((tool) => tool.name === "room_file_save");
  const saved = await coderSave.execute("save-coder", { name: "reports/coder.md", content: "hello from coder" });
  assert.match(saved.content[0].text, /file_id=/);
  assert.equal(room.fileSpace.read({ fileId: saved.details.file_id }).content, "hello from coder");

  // Read-only archetypes stay read-only.
  for (const botId of ["reviewer", "explore"]) {
    assert.equal(roomToolNames(room, botId).includes("room_file_save"), false, `${botId} must not save room files`);
  }

  // The declared surface stays narrow: only the librarian may move/rename files.
  assert.ok(roomToolNames(room, "librarian").includes("room_file_move"));
  for (const botId of ["coder", "writer", "analyst", "reviewer", "explore"]) {
    assert.equal(roomToolNames(room, botId).includes("room_file_move"), false, `${botId} must not move room files`);
  }
});
