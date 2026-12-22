package sample

// Sum returns the total of values.
func Sum(values []int) int {
	// start with zero
	total := 0

	// loop over values
	for _, v := range values {
		total += v
	}

	// ---------- helpers ----------

	// total = total * 2
	// log.Println(total)

	return total
}
