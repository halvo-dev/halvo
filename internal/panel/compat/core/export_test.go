package core

// FailureAnswer is failureAnswer.
var FailureAnswer = failureAnswer

// AnswerFits is answerFits.
var AnswerFits = answerFits

// Checkable is checkable for the tests.
var Checkable = checkable

// DecodeInto is Decode for a type that only the route knows.
func DecodeInto(call *Call, target any) error {
	invalid, err := call.decode(target)
	if err != nil {
		return err
	}
	return call.refuse(invalid)
}

// WithoutIncludes is withoutIncludes.
var WithoutIncludes = withoutIncludes

// Paths is paths.
var Paths = paths
