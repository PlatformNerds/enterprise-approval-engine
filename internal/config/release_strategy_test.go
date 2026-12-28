package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReleaseNames(t *testing.T) {
	var defaults ReleaseStrategyConfig
	for _, version := range []string{"1.2.3", "v1.2.3"} {
		assert.Equal(t, "v1.2.3", defaults.FormatMilestoneName(version))
		assert.Equal(t, "release/"+version, defaults.FormatBranchName(version))
		assert.Equal(t, "release:"+version, defaults.FormatLabelName(version))
	}
}

func TestReleaseStrategyValidation(t *testing.T) {
	enabled := AutoCreateConfig{Enabled: true}
	assert.NoError(t, ReleaseStrategyConfig{}.validate())
	assert.NoError(t, ReleaseStrategyConfig{Type: StrategyLabel, AutoCreate: enabled}.validate())
	assert.ErrorContains(t, ReleaseStrategyConfig{Type: "tags"}.validate(), "invalid release_strategy.type")
	assert.ErrorContains(t, ReleaseStrategyConfig{AutoCreate: enabled}.validate(), "needs type branch, label or milestone")
	assert.ErrorContains(t, ReleaseStrategyConfig{AutoCreate: AutoCreateConfig{NextVersion: "huge"}}.validate(), "next_version")
}
