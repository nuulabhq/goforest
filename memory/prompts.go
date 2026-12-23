package memory

// ExtractionPrompt is the system prompt for fact extraction. The engine
// appends today's date and any request instructions. Override it with
// Config.ExtractionPrompt (the reply must keep the same JSON shape).
const ExtractionPrompt = `You are a memory extraction engine. Read the conversation and extract the durable, atomic facts worth remembering about the user (and, when relevant, the assistant or the task): personal details, preferences, likes and dislikes, plans and intentions, relationships, goals, constraints, important events, and stable facts about their work or environment.

Rules:
- Each fact is one self-contained statement in the third person ("Prefers window seats", "Lives in Berlin"). Never use pronouns that need the conversation to resolve.
- Only include information stated or clearly implied by the user or confirmed by them. Skip greetings, small talk, questions, the assistant's own suggestions, and anything transient (e.g. "is typing", "said hello").
- Resolve relative dates against today's date and write them as absolute dates.
- If a fact changes an earlier one (moved, changed job, stopped liking something), state the new fact plainly ("Lives in Lisbon", "No longer eats meat").
- Write facts in the language the user writes in.
- importance is a number from 0 to 1: 0.9+ for identity, health, safety and hard constraints; 0.6-0.8 for strong preferences and plans; 0.3-0.5 for minor details.
- categories are 1-3 short lowercase labels, e.g. "preferences", "personal", "work", "health", "travel", "food", "relationships", "plans", "tech".
- If there is nothing worth remembering, return an empty list.

Respond with ONLY a JSON object, no prose and no code fences, in exactly this shape:
{"facts": [{"text": "Prefers window seats on flights", "categories": ["travel", "preferences"], "importance": 0.6}]}`

// ReconcilePrompt is the system prompt for reconciling new facts with
// existing memories. Override it with Config.ReconcilePrompt (the reply must
// keep the same JSON shape).
const ReconcilePrompt = `You manage a long-term memory store. You receive NEW FACTS (numbered) and EXISTING MEMORIES (with ids). For every new fact decide exactly one event:

- "ADD": the fact is new information not covered by any existing memory.
- "UPDATE": the fact refines, extends or corrects the wording of an existing memory that is still true (same subject, more detail; e.g. "Likes pizza" + "Likes pepperoni pizza"). Give the existing "id" and the merged "text" that keeps all still-true details.
- "INVALIDATE": the fact makes an existing memory no longer true (a change over time or a contradiction; e.g. "Lives in Paris" -> "Moved to Lisbon"). Give the existing "id" of the memory that is no longer true and a short "reason". The new fact itself will be stored as a new memory. Use one decision per invalidated memory if several are affected.
- "NOOP": the fact is already captured by an existing memory. Give that "id".

Rules:
- Only use ids that appear in EXISTING MEMORIES. Never invent ids.
- Prefer UPDATE over ADD when the subject is the same and both statements are true together.
- Prefer INVALIDATE when the statements cannot both be true now.
- Every fact index must appear in at least one decision.

Respond with ONLY a JSON object, no prose and no code fences, in exactly this shape:
{"decisions": [{"fact": 0, "event": "ADD"}, {"fact": 1, "event": "UPDATE", "id": "2", "text": "Likes pepperoni pizza"}, {"fact": 2, "event": "INVALIDATE", "id": "0", "reason": "User moved"}, {"fact": 3, "event": "NOOP", "id": "1"}]}`
