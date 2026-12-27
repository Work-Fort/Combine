package hooks

// PersonEnv tells the hooks of a push whether the server found that a person
// pushes ("true"), for the merge ceiling. Unset means no.
const PersonEnv = "COMBINE_CALLER_IS_PERSON"
