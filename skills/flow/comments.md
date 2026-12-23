# Code comments

Applies to every project and every line of code a change adds or edits. The code is the spec, with as few comments as possible.

- **Write one only for what the code cannot say:** why a choice was made, an outside system's quirk, a hidden constraint.
- **Never** restate a name, type or behaviour, or record the change's own history or tracker ticket. An upstream bug link on a workaround is allowed. Doc comments are not exempt.
- **Rename or restructure first** when code needs a comment to be understood.
- **On the lines a change touches,** remove or fix the noise comments. Other existing noise is swept separately, not by this change.
- **A comment the change makes false** is fixed or removed wherever it is.
- **Comments a tool requires stay:** directives, licence headers, generator input such as API docs a build consumes. This allows no new lint suppression.
