package runtime

// testPolicy trusts exactly the given local images.
func testPolicy(images ...string) Policy {
	p, err := NewPolicy(images, nil)
	if err != nil {
		panic(err)
	}
	return p
}
