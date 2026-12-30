package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var judgeVerdictRe = regexp.MustCompile(`\b(yes|no)\b`)

// judgeAnswer asks the judge model to score a candidate answer against the
// benchmark's fixed rubric. It returns a nil verdict (and a non-nil error) when
// the judge call fails or the response does not contain a yes/no verdict.
func judgeAnswer(
	ctx context.Context,
	client *LLMClient,
	datasetName string,
	q *Question,
	candidate string,
) (*bool, string, error) {
	prompt := buildJudgePrompt(datasetName, q, candidate)
	raw, err := client.CompleteWithOptions(ctx, "", prompt, 64, 0)
	if err != nil {
		return nil, "", err
	}
	raw = strings.TrimSpace(raw)
	verdict := parseJudgeVerdict(raw)
	if verdict == nil {
		return nil, raw, fmt.Errorf("unparseable judge verdict: %q", raw)
	}
	return verdict, raw, nil
}

func parseJudgeVerdict(raw string) *bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	matches := judgeVerdictRe.FindAllStringIndex(lower, -1)
	if len(matches) == 0 {
		return nil
	}
	first := lower[matches[0][0]:matches[0][1]]
	distinct := map[string]bool{}
	for _, m := range matches {
		distinct[lower[m[0]:m[1]]] = true
	}
	if len(distinct) == 1 {
		v := first == "yes"
		return &v
	}
	// If the response mentions both yes and no, trust it only when the first
	// word is a leading verdict (for example "Yes, ..." / "**No.**"), not an
	// echoed rubric such as "Answer yes or no only".
	prefix := lower[:matches[0][0]]
	if strings.IndexFunc(prefix, unicode.IsLetter) >= 0 {
		return nil
	}
	v := first == "yes"
	return &v
}

func buildJudgePrompt(datasetName string, q *Question, candidate string) string {
	if datasetName == DatasetLongMemEvalS {
		return buildLongMemEvalJudgePrompt(q, candidate)
	}
	return buildLoCoMoJudgePrompt(q, candidate)
}

const genericCorrectnessTemplate = `I will give you a question, a correct answer, and a response from a model. Please answer yes if the response contains the correct answer. Otherwise, answer no. If the response is equivalent to the correct answer or contains all the intermediate steps to get the correct answer, you should also answer yes. If the response only contains a subset of the information required by the answer, answer no.

Question: %s

Correct Answer: %s

Model Response: %s

Is the model response correct? Answer yes or no only.`

func buildLoCoMoJudgePrompt(q *Question, candidate string) string {
	if q.IsAbstention {
		expected := "The information is not available in the conversation (or is not mentioned in it). The model should say so or reject the question's premise instead of guessing."
		if q.GoldAnswer != "" && q.GoldAnswer != "No information available" {
			expected = fmt.Sprintf(
				"The correct answer is: %s. Answers that adopt the misleading premise are incorrect.",
				q.GoldAnswer,
			)
		}
		return fmt.Sprintf(
			`I will give you a question that tests whether a model avoids answering from a false premise or missing information, and a response from a model. Please answer yes if the response correctly states that the information is not available or not mentioned, or correctly rejects the false premise. Otherwise, answer no. If the response adopts the false premise and answers as if it were true, answer no.

Question: %s

Expected behavior: %s

Model Response: %s

Is the model response correct? Answer yes or no only.`,
			q.Text,
			expected,
			candidate,
		)
	}
	return fmt.Sprintf(genericCorrectnessTemplate, q.Text, q.GoldAnswer, candidate)
}

func buildLongMemEvalJudgePrompt(q *Question, candidate string) string {
	if q.IsAbstention {
		return fmt.Sprintf(
			`I will give you an unanswerable question, an explanation, and a response from a model. Please answer yes if the model correctly identifies the question as unanswerable. The model could say that the information is incomplete, or some other information is given but the asked information is not.

Question: %s

Explanation: %s

Model Response: %s

Does the model correctly identify the question as unanswerable? Answer yes or no only.`,
			q.Text,
			q.GoldAnswer,
			candidate,
		)
	}

	switch strings.ToLower(strings.TrimSpace(q.Category)) {
	case "temporal-reasoning":
		return fmt.Sprintf(
			`I will give you a question, a correct answer, and a response from a model. Please answer yes if the response contains the correct answer. Otherwise, answer no. If the response is equivalent to the correct answer or contains all the intermediate steps to get the correct answer, you should also answer yes. If the response only contains a subset of the information required by the answer, answer no. In addition, do not penalize off-by-one errors for the number of days. If the question asks for the number of days/weeks/months, etc., and the model makes off-by-one errors (e.g., predicting 19 days when the answer is 18), the model's response is still correct.

Question: %s

Correct Answer: %s

Model Response: %s

Is the model response correct? Answer yes or no only.`,
			q.Text,
			q.GoldAnswer,
			candidate,
		)
	case "knowledge-update":
		return fmt.Sprintf(
			`I will give you a question, a correct answer, and a response from a model. Please answer yes if the response contains the correct answer. Otherwise, answer no. If the response contains some previous information along with an updated answer, the response should be considered as correct as long as the updated answer is the required answer.

Question: %s

Correct Answer: %s

Model Response: %s

Is the model response correct? Answer yes or no only.`,
			q.Text,
			q.GoldAnswer,
			candidate,
		)
	case "single-session-preference":
		return fmt.Sprintf(
			`I will give you a question, a rubric for desired personalized response, and a response from a model. Please answer yes if the response satisfies the desired response. Otherwise, answer no. The model does not need to reflect all the points in the rubric. The response is correct as long as it recalls and utilizes the user's personal information correctly.

Question: %s

Rubric: %s

Model Response: %s

Is the model response correct? Answer yes or no only.`,
			q.Text,
			q.GoldAnswer,
			candidate,
		)
	default:
		return fmt.Sprintf(genericCorrectnessTemplate, q.Text, q.GoldAnswer, candidate)
	}
}
